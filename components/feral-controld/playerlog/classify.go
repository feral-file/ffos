// Package playerlog streams the display host's log to the FF1 log pipeline as
// service "player": one record per recognized line, carrying only a fixed
// component label and a level.
//
// The source is the kiosk unit's output file (chromium-kiosk.service appends
// stdout and stderr to ~/.logs/chromium.log). Everything the player stack
// prints lands there: feral-display and its libmpv, CEF and egress workers,
// the cage compositor, and start-kiosk.sh. The line text is never uploaded:
// it carries artwork URLs, artwork console output and device paths, and the
// stream is public and unauthenticated. This is the contract the retired web
// player's /api/logs bridge kept (component label + level only).
package playerlog

import (
	"regexp"
	"strings"
)

// Levels, as the FF1 log schema spells them. Debug and trace never leave the
// device, the same remote threshold as controld's own records.
const (
	levelInfo  = "info"
	levelWarn  = "warn"
	levelError = "error"
	levelFatal = "fatal"
)

// Component labels. They are the only text a record carries, so they are
// constants: nothing from a line is ever copied into one.
const (
	labelArtworkConsole = "artwork.console"
	labelBrowser        = "browser"
	labelCapture        = "capture"
	labelCEF            = "cef"
	labelCEFContent     = "cef.content"
	labelCEFGPU         = "cef.gpu"
	labelCEFMedia       = "cef.media"
	labelCEFNet         = "cef.net"
	labelCEFUI          = "cef.ui"
	labelCompositor     = "compositor"
	labelEgress         = "egress"
	labelHost           = "host"
	labelInput          = "input"
	labelKiosk          = "kiosk"
	labelMedia          = "media"
	labelMigration      = "migration"
	labelPresentation   = "presentation"
	labelProfile        = "profile"
	labelProtocol       = "protocol"
	labelRenderer       = "renderer"
	labelSandbox        = "sandbox"
	labelSetupUI        = "setup_ui"
)

var (
	// Chromium/CEF: [pid:tid:MMDD/HHMMSS.micros:LEVEL:path/file.cc(line)] text
	cefLine = regexp.MustCompile(`^\[\d+:\d+:\d{4}/\d{6}\.\d+:([A-Z0-9]+):([^\]]*)\]`)
	// wlroots/cage: HH:MM:SS.mmm [LEVEL] [path] text
	compositorLine = regexp.MustCompile(`^\d{2}:\d{2}:\d{2}\.\d{3} \[([A-Z]+)\] `)
	// Go's log package in the egress proxy: YYYY/MM/DD HH:MM:SS text
	egressLine = regexp.MustCompile(`^\d{4}/\d{2}/\d{2} \d{2}:\d{2}:\d{2} `)
	// start-kiosk.sh: YYYY-MM-DD HH:MM:SS [LEVEL] text
	kioskLine = regexp.MustCompile(`^\d{4}-\d{2}-\d{2} \d{2}:\d{2}:\d{2} \[([A-Z]+)\] `)
)

// hostPrefixes are feral-display's own stderr lines (components/feral-display/src)
// and the kiosk's health probe, matched by their fixed leading text. Order
// matters only where one prefix starts another ("media worker: " before
// "media ").
var hostPrefixes = []struct {
	prefix, label, level string
}{
	{"feral-display: ", labelHost, levelFatal},
	{"CEF refused the next host tick", labelHost, levelFatal},
	{"CEF shutdown exceeded", labelHost, levelFatal},
	{"Cannot resolve feral-display executable", labelHost, levelFatal},
	{"A private browser profile is required", labelHost, levelFatal},
	// SDL's notice when cage goes away: every kiosk stop prints it.
	{"ERROR: Wayland display connection closed", labelHost, levelWarn},
	{"media worker: ", labelMedia, levelError},
	{"media raster: ", labelMedia, levelInfo},
	// libmpv messages: the host forwards only warn and error (media_load.hpp).
	{"media ", labelMedia, levelWarn},
	{"browser: ", labelBrowser, levelWarn},
	{"CEF artwork ", labelBrowser, levelInfo},
	{"Artwork sandbox: ", labelSandbox, levelError},
	{"Artwork ", labelBrowser, levelWarn},
	{"renderer ", labelRenderer, levelWarn},
	{"bundled_decoder ", labelRenderer, levelInfo},
	{"input: ", labelInput, levelWarn},
	{"Setup backdrop", labelSetupUI, levelError},
	{"presentation_metrics ", labelPresentation, levelInfo},
	{"presentation driver=", labelPresentation, levelInfo},
	{"Could not write presentation diagnostic", labelPresentation, levelWarn},
	{"Browser profile ", labelProfile, levelWarn},
	{"Legacy ", labelMigration, levelWarn},
	{"Closing a subscriber", labelProtocol, levelWarn},
	{"Cannot create the off-screen browser", labelCapture, levelError},
	{"Cannot register captured response streams", labelCapture, levelError},
	{"Native player readiness timed out", labelKiosk, levelError},
	// wlroots asserts in wlr_backend_finish while cage tears down; it is the
	// shutdown path of every kiosk stop, not a crash of a running wall.
	{"cage: backend/backend.c:", labelCompositor, levelWarn},
	{"cage: ", labelCompositor, levelFatal},
}

// cefDirs maps a Chromium source directory to its label. Directories outside
// the table still stream, as plain "cef".
var cefDirs = map[string]string{
	"content":    labelCEFContent,
	"gpu":        labelCEFGPU,
	"media":      labelCEFMedia,
	"net":        labelCEFNet,
	"ui":         labelCEFUI,
	"components": labelCEF,
	"cc":         labelCEFGPU,
	"viz":        labelCEFGPU,
}

// classify returns the label and level of one log line, or ok=false when the
// line is not streamed: unrecognized, below Info, or known noise.
func classify(line string) (label, level string, ok bool) {
	if strings.TrimSpace(line) == "" || line[0] == '\t' || line[0] == ' ' {
		// Blank lines and the indented continuation of multi-line messages
		// (Fontconfig's directory list) belong to the line before.
		return "", "", false
	}
	if m := cefLine.FindStringSubmatch(line); m != nil {
		return classifyCEF(m[1], m[2], line)
	}
	if m := compositorLine.FindStringSubmatch(line); m != nil {
		// wlroots prints ~70 Info lines of device enumeration on every kiosk
		// start and nothing at Info afterwards; start-kiosk.sh's own Info line
		// already marks the start. Only its warnings and errors stream.
		level, ok := mapLevel(m[1])
		if !ok || level == levelInfo || embeddedWlrootsNoise(line) {
			return "", "", false
		}
		return labelCompositor, level, true
	}
	if m := kioskLine.FindStringSubmatch(line); m != nil {
		level, ok := mapLevel(m[1])
		return labelKiosk, level, ok
	}
	if loc := egressLine.FindStringIndex(line); loc != nil {
		return classifyEgress(line[loc[1]:])
	}
	for _, p := range hostPrefixes {
		if strings.HasPrefix(line, p.prefix) {
			return p.label, p.level, true
		}
	}
	return "", "", false
}

// embeddedWlrootsNoise matches the two errors that feral-display's own
// embedded wlroots (src/browser_surface.c, the compositor its CEF browsers
// draw into) prints each time the host starts an artwork browser, so once per
// artwork change (about every five minutes on a rotating playlist):
//   - "[EGL] command: eglSwapInterval, error: EGL_BAD_CONTEXT": wlroots' EGL
//     debug callback seeing SDL's Wayland_GLES_MakeCurrent call
//     eglSwapInterval after Presentation::activate() releases the context
//     wlroots left current (SDL_GL_MakeCurrent(window, nullptr)). Nothing is
//     current at that call; the next MakeCurrent sets the interval anyway.
//   - "[types/wlr_linux_dmabuf_v1.c:…] Failed to get backend DRM FD": the
//     embedded compositor's headless backend has no DRM device to advertise
//     in DMA-BUF feedback; imports still go through its renderer.
//
// Both are a constant per-device baseline, not a fault.
func embeddedWlrootsNoise(line string) bool {
	return strings.Contains(line, "[ERROR] [EGL] command: eglSwapInterval, error: EGL_BAD_CONTEXT (0x3006)") ||
		(strings.Contains(line, "[ERROR] [types/wlr_linux_dmabuf_v1.c:") && strings.HasSuffix(line, "] Failed to get backend DRM FD"))
}

// classifyEgress judges a Go log line from the egress proxy. Its net/http
// server reports refused artwork requests as "http: proxy error: …": that is
// a work reaching for a route the sandbox does not grant, not a device fault.
// The proxy's only own log calls are its two log.Fatal exits.
func classifyEgress(text string) (string, string, bool) {
	if strings.HasPrefix(text, "http: proxy error: non-public address") {
		return "", "", false
	}
	if strings.HasPrefix(text, "http: ") {
		return labelEgress, levelInfo, true
	}
	return labelEgress, levelFatal, true
}

func classifyCEF(severity, location, line string) (string, string, bool) {
	level, ok := mapLevel(severity)
	if !ok {
		return "", "", false
	}
	if strings.HasPrefix(location, "CONSOLE") {
		// An artwork's own console.* output, relayed by Chromium.
		return labelArtworkConsole, level, true
	}
	// Known startup noise: CEF cannot reach a session or system D-Bus on the
	// FF1 and retries per process (thousands of lines a day), and Ozone
	// reports the same Wayland/Vulkan notice for every browser process.
	// The DevTools pipe closes whenever the host retires a browser.
	if strings.HasPrefix(location, "dbus/") || strings.Contains(line, "is not compatible with Vulkan") ||
		strings.HasPrefix(location, "content/browser/devtools/devtools_pipe_handler.cc") {
		return "", "", false
	}
	dir, _, _ := strings.Cut(location, "/")
	if label, known := cefDirs[dir]; known {
		return label, level, true
	}
	return labelCEF, level, true
}

// mapLevel maps the producers' severity words onto the schema's levels;
// ok=false for anything below Info.
func mapLevel(severity string) (string, bool) {
	switch severity {
	case "INFO":
		return levelInfo, true
	case "WARNING", "WARN":
		return levelWarn, true
	case "ERROR":
		return levelError, true
	case "FATAL":
		return levelFatal, true
	default:
		// VERBOSE1.., DEBUG, TRACE, and anything unknown stay local.
		return "", false
	}
}

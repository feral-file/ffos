package main

import (
	"context"
	"errors"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"go.uber.org/zap"

	"github.com/feral-file/ffos-user/components/feral-controld/commandrouter"
	"github.com/feral-file/ffos-user/components/feral-controld/commands"
	"github.com/feral-file/ffos-user/components/feral-controld/playercontrol"
	"github.com/feral-file/ffos-user/components/feral-controld/playerresponse"
)

// Variables so tests can shorten them.
var (
	// defaultFollowInterval is how often display.json is read again.
	defaultFollowInterval = 5 * time.Minute
	// defaultFollowPlayerWait is the retry while the player is not up yet, so
	// the read at start is not put off by a whole interval at boot.
	defaultFollowPlayerWait = 5 * time.Second
)

var errDefaultFollowPlayerNotReady = errors.New("player not ready")

// defaultRecord is this FF1's default playlist: the last one seen on the wall,
// which is what tells "playing the default" after display.json has moved on,
// and the last one sent to the player. A sent one may take the wall much later
// (a timed cast) or never, so it becomes the default only once it is seen
// there. It survives restarts, reboots and OTA updates, as two lines: shown,
// then sent.
type defaultRecord struct {
	path string
	mu   sync.Mutex
}

// read returns both URLs. A device that never recorded one is taken to be on
// the built-in default, which is what it played unless display.json had already
// moved.
func (r *defaultRecord) read() (shown, sent string, found bool, err error) {
	raw, err := os.ReadFile(r.path)
	if errors.Is(err, fs.ErrNotExist) {
		return nativeDefaultPlaylistURL, "", false, nil
	}
	if err != nil {
		return "", "", false, err
	}
	shown, sent, _ = strings.Cut(strings.TrimSpace(string(raw)), "\n")
	if shown == "" {
		return nativeDefaultPlaylistURL, "", false, nil
	}
	return shown, sent, true, nil
}

// cast records a default the player has taken. One sent earlier that has taken
// the wall since is kept as shown before url replaces it.
func (r *defaultRecord) cast(url string, onWall func(string) bool) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	shown, sent, _, err := r.read()
	if err != nil {
		return err
	}
	if sent != "" && onWall(sent) {
		shown = sent
	}
	if onWall(url) {
		return r.write(url, "")
	}
	return r.write(shown, url)
}

// confirm returns the default on record, after making the sent one that if the
// wall shows it now.
func (r *defaultRecord) confirm(onWall func(string) bool) (shown string, found bool, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	shown, sent, found, err := r.read()
	if err != nil || sent == "" || !onWall(sent) {
		return shown, found, err
	}
	return sent, true, r.write(sent, "")
}

// seed records url on a device that has no record yet.
func (r *defaultRecord) seed(url string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, _, found, err := r.read(); err != nil || found {
		return err
	}
	return r.write(url, "")
}

// recording returns a context under which a cast of the default url is recorded
// as the player takes it, before the next cast can land, so records keep the
// order of playback. A player that cannot be asked leaves url as sent only.
func (r *defaultRecord) recording(ctx context.Context, player playercontrol.Player, url string, logger *zap.Logger) context.Context {
	return playercontrol.WithAfterReplace(ctx, func() {
		state, stateErr := player.Snapshot(ctx)
		onWall := func(u string) bool { return stateErr == nil && state.PlaysPlaylistURL(u) }
		if err := r.cast(url, onWall); err != nil {
			logger.Warn("Could not record the default playlist", zap.Error(err))
		}
	})
}

func (r *defaultRecord) write(shown, sent string) error {
	if err := os.MkdirAll(filepath.Dir(r.path), 0750); err != nil {
		return err
	}
	tmp := r.path + ".tmp"
	file, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0600) //nolint:gosec // our own state path
	if err != nil {
		return err
	}
	_, err = file.WriteString(shown + "\n" + sent + "\n")
	if err = errors.Join(err, file.Sync(), file.Close()); err != nil {
		return err
	}
	return os.Rename(tmp, r.path)
}

// defaultFollower moves a device playing the default playlist to the new one
// when display.json is pointed elsewhere (feral-file/ffos#347). The playlist
// refresher re-fetches the URL on screen and never reads display.json, so
// without this a new pointer only reached devices that got a default push.
type defaultFollower struct {
	player playercontrol.Player
	router commandrouter.Handler
	// pointer reads display.json. An unreadable file is an error, never the
	// built-in URL: that would look like the default had moved.
	pointer func(context.Context) (string, error)
	record  *defaultRecord
	logger  *zap.Logger
}

// displayConfigPointer reads the default URL display.json names, with no
// fallback (see defaultFollower.pointer).
func displayConfigPointer(client *http.Client, configURL string) func(context.Context) (string, error) {
	return func(ctx context.Context) (string, error) {
		return readDisplayConfig(ctx, client, configURL)
	}
}

// run reads the pointer at start and then every defaultFollowInterval.
func (f *defaultFollower) run(ctx context.Context) {
	for {
		wait := defaultFollowInterval
		if err := f.follow(ctx); errors.Is(err, errDefaultFollowPlayerNotReady) {
			wait = defaultFollowPlayerWait
		} else if err != nil && ctx.Err() == nil {
			f.logger.Warn("Default playlist not followed; trying again later", zap.Error(err))
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

// follow is one pass: when display.json names another URL than the default on
// record and the player is on that default, cast the new one. A cast the player
// merely accepted may never take the wall (a timed one can be refused later),
// so until it does the old default stays on record and the switch is retried.
func (f *defaultFollower) follow(ctx context.Context) error {
	if _, err := f.player.Snapshot(ctx); err != nil {
		return errDefaultFollowPlayerNotReady
	}
	next, err := f.pointer(ctx)
	if err != nil {
		return err
	}
	// Read after the fetch above: playback may have changed during it.
	state, err := f.player.Snapshot(ctx)
	if err != nil {
		return errDefaultFollowPlayerNotReady
	}
	current, found, err := f.record.confirm(state.PlaysPlaylistURL)
	if err != nil {
		return err
	}
	if next == current {
		if found {
			return nil
		}
		return f.record.seed(next)
	}
	if !state.PlaysPlaylistURL(current) || state.HasPendingCast() {
		return nil
	}
	// The same pipeline as any cast. The host is asked again, after the
	// playlist has been fetched, that nothing else was selected meanwhile.
	castCtx := playercontrol.WithOnlyIfPlaylistURL(commandrouter.WithoutRejectionNotice(ctx), current)
	result, err := f.router.Process(f.record.recording(castCtx, f.player, next, f.logger), commands.Command{
		Type: commands.CMD_DISPLAY_PLAYLIST,
		Arguments: map[string]any{
			"playlistUrl":    next,
			"contentContext": "curated",
		},
	})
	if err != nil {
		return err
	}
	if !playerresponse.OK(result) {
		return errors.New("the player did not take the new default playlist")
	}
	f.logger.Info("Default playlist moved; sent the new one", zap.String("url", next))
	return nil
}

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

// defaultRecord is the default playlist URL this FF1 last recorded: the last
// default it put on the wall, or the last pointer it saw while playing
// something else. It is what tells "playing the default" after display.json
// has moved on, so it survives restarts, reboots and OTA updates.
type defaultRecord struct {
	path string
	mu   sync.Mutex
}

// load returns the recorded URL. A device that never recorded one is taken to
// be on the built-in default, which is what it played unless display.json had
// already moved.
func (r *defaultRecord) load() (url string, found bool, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	raw, err := os.ReadFile(r.path)
	if errors.Is(err, fs.ErrNotExist) {
		return nativeDefaultPlaylistURL, false, nil
	}
	if err != nil {
		return "", false, err
	}
	if url = strings.TrimSpace(string(raw)); url == "" {
		return nativeDefaultPlaylistURL, false, nil
	}
	return url, true, nil
}

func (r *defaultRecord) save(url string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := os.MkdirAll(filepath.Dir(r.path), 0750); err != nil {
		return err
	}
	tmp := r.path + ".tmp"
	file, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0600) //nolint:gosec // our own state path
	if err != nil {
		return err
	}
	_, err = file.WriteString(url + "\n")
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

// follow is one pass. The record moves only once the device is where the new
// pointer says, or is playing something else, so a failed switch is retried.
func (f *defaultFollower) follow(ctx context.Context) error {
	if _, err := f.player.Snapshot(ctx); err != nil {
		return errDefaultFollowPlayerNotReady
	}
	next, err := f.pointer(ctx)
	if err != nil {
		return err
	}
	previous, found, err := f.record.load()
	if err != nil {
		return err
	}
	if next == previous {
		if found {
			return nil
		}
		return f.record.save(next)
	}
	// Read after the fetch above: playback may have changed during it.
	state, err := f.player.Snapshot(ctx)
	if err != nil {
		return errDefaultFollowPlayerNotReady
	}
	switch {
	case state.PlaysPlaylistURL(previous) && !state.HasPendingCast(previous):
		// The same pipeline as any cast. The host is asked again, after the
		// playlist has been fetched, that nothing else was selected meanwhile.
		castCtx := playercontrol.WithOnlyIfPlaylistURL(commandrouter.WithoutRejectionNotice(ctx), previous)
		result, err := f.router.Process(castCtx, commands.Command{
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
		f.logger.Info("Default playlist moved; now playing the new one", zap.String("url", next))
	case state.HoldsCastOf(previous):
		// The old default is still to come, or a replace would cancel a cast
		// that is. Keep the record and look again once it has taken the screen.
		return nil
	}
	return f.record.save(next)
}

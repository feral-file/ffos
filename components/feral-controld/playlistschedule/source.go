package playlistschedule

import (
	"bytes"

	"github.com/feral-file/ffos-user/components/feral-controld/dp1"
	"github.com/feral-file/ffos-user/components/feral-controld/sigverify"
)

type Source struct {
	PlaylistURL     string        `json:"playlistUrl,omitempty"`
	DynamicPlaylist *dp1.Playlist `json:"dynamicPlaylist,omitempty"`
	ContentContext  string        `json:"contentContext,omitempty"`
	// StaticDocument is an inline cast's own bytes, kept only when it
	// schedules series: the unexpanded document a later cutover is resolved
	// from (feral-file/ffos-user#558). Verdict is its signature verdict, not
	// persisted — after a restart the refresh reports "not verified".
	StaticDocument []byte `json:"staticDocument,omitempty"`
	// Derived marks a StaticDocument controld built from an already admitted
	// one, which has no signature of its own to check again.
	Derived bool               `json:"derived,omitempty"`
	Verdict *sigverify.Verdict `json:"-"`
}

func (s Source) IsZero() bool {
	return s.PlaylistURL == "" && s.DynamicPlaylist == nil && len(s.StaticDocument) == 0
}

func snapshotSource(source Source) Source {
	return Source{
		PlaylistURL:     source.PlaylistURL,
		DynamicPlaylist: cloneSourcePlaylist(source.DynamicPlaylist),
		ContentContext:  source.ContentContext,
		StaticDocument:  bytes.Clone(source.StaticDocument),
		Derived:         source.Derived,
		Verdict:         source.Verdict,
	}
}

func cloneSourcePlaylist(p *dp1.Playlist) *dp1.Playlist {
	if p == nil {
		return nil
	}
	clone := clonePlaylist(p)
	// A dynamic source's items are resolved again from its query. Items the
	// document carries beside the query are its own, and nothing else has them.
	if !p.HasStaticBesideQuery() {
		clone.Items = nil
	}
	return clone
}

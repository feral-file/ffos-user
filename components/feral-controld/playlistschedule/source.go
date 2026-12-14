package playlistschedule

import (
	"bytes"
	"reflect"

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
	StaticDocument []byte             `json:"staticDocument,omitempty"`
	Verdict        *sigverify.Verdict `json:"-"`
}

func (s Source) IsZero() bool {
	return s.PlaylistURL == "" && s.DynamicPlaylist == nil && len(s.StaticDocument) == 0
}

func (s Source) Matches(other Source) bool {
	if s.PlaylistURL != "" || other.PlaylistURL != "" {
		return s.PlaylistURL != "" && s.PlaylistURL == other.PlaylistURL && s.ContentContext == other.ContentContext
	}
	if s.DynamicPlaylist != nil || other.DynamicPlaylist != nil {
		return s.ContentContext == other.ContentContext && dynamicPlaylistSourceMatches(s.DynamicPlaylist, other.DynamicPlaylist)
	}
	if len(s.StaticDocument) > 0 || len(other.StaticDocument) > 0 {
		return s.ContentContext == other.ContentContext && bytes.Equal(s.StaticDocument, other.StaticDocument)
	}
	return false
}

func snapshotSource(source Source) Source {
	return Source{
		PlaylistURL:     source.PlaylistURL,
		DynamicPlaylist: cloneSourcePlaylist(source.DynamicPlaylist),
		ContentContext:  source.ContentContext,
		StaticDocument:  bytes.Clone(source.StaticDocument),
		Verdict:         source.Verdict,
	}
}

func dynamicPlaylistSourceMatches(a, b *dp1.Playlist) bool {
	if a == nil || b == nil {
		return false
	}
	if a.ID != b.ID {
		return false
	}
	return reflect.DeepEqual(a.DynamicQuery, b.DynamicQuery) &&
		reflect.DeepEqual(a.DynamicQueries, b.DynamicQueries)
}

func cloneSourcePlaylist(p *dp1.Playlist) *dp1.Playlist {
	if p == nil {
		return nil
	}
	clone := clonePlaylist(p)
	clone.Items = nil
	return clone
}

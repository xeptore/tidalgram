package types

type LinkKind int

func (k LinkKind) String() string {
	switch k {
	case LinkKindUnknown:
	case LinkKindPlaylist:
		return "playlist"
	case LinkKindMix:
		return "mix"
	case LinkKindAlbum:
		return "album"
	case LinkKindTrack:
		return "track"
	case LinkKindArtist:
		return "artist"
	case LinkKindArtistCredits:
		return "credits"
	case LinkKindVideo:
		return "video"
	}

	return "unknown"
}

const (
	LinkKindUnknown LinkKind = iota
	LinkKindPlaylist
	LinkKindMix
	LinkKindAlbum
	LinkKindTrack
	LinkKindArtist
	LinkKindArtistCredits
	LinkKindVideo
)

type Link struct {
	Kind LinkKind
	ID   string
}

// ValidMediaID reports whether id can be used as a single URL and file path component.
func ValidMediaID(id string) bool {
	if len(id) == 0 || len(id) > 128 {
		return false
	}
	for _, c := range id {
		if c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c == '-' || c == '_' {
			continue
		}

		return false
	}

	return true
}

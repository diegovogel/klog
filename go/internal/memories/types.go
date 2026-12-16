package memories

import (
	"slices"

	"github.com/diegovogel/klog/internal/store"
)

// Types is Memory::types: "text" when the content is PHP-truthy (not NULL,
// "" or "0"), then "webclip" when the memory has a live clipping, then
// "photo", "video" and "audio" for each media type in the order the media
// come (the card's order, by id), each once. clippings is the number of
// live clippings, media the live media.
func Types(content store.Text, clippings int, media []store.Media) []string {
	types := []string{}
	if content.Valid && content.V != "" && content.V != "0" {
		types = append(types, "text")
	}
	if clippings > 0 {
		types = append(types, "webclip")
	}
	var seen []store.MediaType
	for _, m := range media {
		if slices.Contains(seen, m.Type) {
			continue
		}
		seen = append(seen, m.Type)
		switch m.Type {
		case store.MediaImage:
			types = append(types, "photo")
		case store.MediaVideo:
			types = append(types, "video")
		case store.MediaAudio:
			types = append(types, "audio")
		}
	}
	return types
}

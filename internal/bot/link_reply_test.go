package bot //nolint:testpackage // Verify the private link extraction and reply parameters without exporting them.

import (
	"testing"
	"unicode/utf16"

	"github.com/PaulSonOfLars/gotgbot/v2"
)

func TestLinkReplyQuotesExactOccurrence(t *testing.T) {
	t.Parallel()

	const (
		url    = "https://tidal.com/browse/album/123/u?ref=test"
		prefix = "🎵 "
		gap    = " and "
	)
	first := int64(len(utf16.Encode([]rune(prefix))))
	second := first + int64(len(url)+len(gap))
	msg := &gotgbot.Message{ //nolint:exhaustruct_v5
		MessageId: 42,
		Text:      prefix + url + gap + url,
		Entities: []gotgbot.MessageEntity{
			{Type: "url", Offset: first, Length: int64(len(url))},           //nolint:exhaustruct_v5
			{Type: "bold", Offset: second - 1, Length: int64(len(url)) + 1}, //nolint:exhaustruct_v5
			{Type: "url", Offset: second, Length: int64(len(url))},          //nolint:exhaustruct_v5
		},
	}

	links := extractMessageLinks(msg)
	if len(links) != 2 {
		t.Fatalf("got %d links, want 2", len(links))
	}
	for i, offset := range []int64{first, second} {
		reply := links[i].replyParameters(msg)
		if reply.MessageId != msg.MessageId || reply.Quote != url || reply.QuotePosition != offset {
			t.Fatalf("link %d reply = %+v, want exact URL at offset %d", i, reply, offset)
		}
		if links[i].ID != "123" {
			t.Errorf("link %d ID = %q, want 123", i, links[i].ID)
		}
	}

	entities := links[1].replyParameters(msg).QuoteEntities
	if len(entities) != 1 {
		t.Fatalf("got %d quote entities, want 1", len(entities))
	}
	if entity := entities[0]; entity.Type != "bold" || entity.Offset != 0 || entity.Length != int64(len(url)) {
		t.Errorf("quote entity = %+v, want bold formatting over the quoted URL", entity)
	}
}

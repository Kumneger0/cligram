package client

import (
	"testing"

	"github.com/gotd/td/tg"
)

func TestExtractMessageDetails(t *testing.T) {
	docMsg := &tg.Message{
		ID:      42,
		Out:     true,
		Message: "attached",
		Media: &tg.MessageMediaDocument{
			Document: &tg.Document{
				ID:            100,
				AccessHash:    200,
				FileReference: []byte("ref"),
				MimeType:      "application/pdf",
				Size:          1234,
				Attributes: []tg.DocumentAttributeClass{
					&tg.DocumentAttributeFilename{FileName: "doc.pdf"},
				},
			},
		},
	}

	id, msg := extractMessageDetails(&tg.Updates{
		Updates: []tg.UpdateClass{
			&tg.UpdateMessageID{ID: 42, RandomID: 999},
			&tg.UpdateNewMessage{Message: docMsg},
		},
	}, "attached")
	if id == nil || *id != 42 {
		t.Fatalf("expected id 42, got %v", id)
	}
	if msg != docMsg {
		t.Fatalf("expected extracted *tg.Message to match docMsg")
	}

	chanMsg := &tg.Message{ID: 99, Out: true, Message: "channel media"}
	id2, msg2 := extractMessageDetails(&tg.UpdatesCombined{
		Updates: []tg.UpdateClass{
			&tg.UpdateNewChannelMessage{Message: chanMsg},
		},
	}, "channel media")
	if id2 == nil || *id2 != 99 {
		t.Fatalf("expected id 99, got %v", id2)
	}
	if msg2 != chanMsg {
		t.Fatalf("expected extracted channel *tg.Message")
	}

	id3, msg3 := extractMessageDetails(&tg.UpdateShort{
		Update: &tg.UpdateNewMessage{Message: docMsg},
	}, "")
	if id3 == nil || *id3 != 42 || msg3 != docMsg {
		t.Fatalf("expected UpdateShort to extract id 42 and docMsg, got id=%v msg=%v", id3, msg3)
	}

	webMedia := &tg.MessageMediaWebPage{Webpage: &tg.WebPageEmpty{}}
	id4, msg4 := extractMessageDetails(&tg.UpdateShortSentMessage{
		ID:    77,
		Out:   true,
		Date:  1700000000,
		Media: webMedia,
	}, "https://example.com")
	if id4 == nil || *id4 != 77 {
		t.Fatalf("expected id 77, got %v", id4)
	}
	if msg4 == nil || msg4.Message != "https://example.com" || msg4.Media != webMedia {
		t.Fatalf("expected UpdateShortSentMessage with Media to build *tg.Message, got %+v", msg4)
	}

	id5, msg5 := extractMessageDetails(&tg.UpdateShortSentMessage{ID: 88, Out: true}, "plain")
	if id5 == nil || *id5 != 88 || msg5 != nil {
		t.Fatalf("expected plain UpdateShortSentMessage to return id 88 and nil msg, got id=%v msg=%v", id5, msg5)
	}

	idNil, msgNil := extractMessageDetails(nil, "")
	if idNil != nil || msgNil != nil {
		t.Fatalf("expected nil, nil for nil UpdatesClass")
	}
}

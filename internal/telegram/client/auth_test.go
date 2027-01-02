package client

import (
	"strings"
	"testing"

	"github.com/gotd/td/tg"
)

func TestFormatSentCodeMessage(t *testing.T) {
	tests := []struct {
		name     string
		sentCode *tg.AuthSentCode
		wantSub  string
	}{
		{
			name:     "telegram app",
			sentCode: &tg.AuthSentCode{Type: &tg.AuthSentCodeTypeApp{Length: 5}},
			wantSub:  "Telegram app",
		},
		{
			name:     "sms",
			sentCode: &tg.AuthSentCode{Type: &tg.AuthSentCodeTypeSMS{Length: 5}},
			wantSub:  "SMS",
		},
		{
			name:     "email code",
			sentCode: &tg.AuthSentCode{Type: &tg.AuthSentCodeTypeEmailCode{EmailPattern: "k***@example.com", Length: 6}},
			wantSub:  "k***@example.com",
		},
		{
			name:     "setup email required",
			sentCode: &tg.AuthSentCode{Type: &tg.AuthSentCodeTypeSetUpEmailRequired{}},
			wantSub:  "setting up a login email",
		},
		{
			name:     "firebase sms",
			sentCode: &tg.AuthSentCode{Type: &tg.AuthSentCodeTypeFirebaseSMS{}},
			wantSub:  "Firebase",
		},
		{
			name:     "fragment sms",
			sentCode: &tg.AuthSentCode{Type: &tg.AuthSentCodeTypeFragmentSMS{URL: "https://fragment.com"}},
			wantSub:  "Fragment",
		},
		{
			name:     "call",
			sentCode: &tg.AuthSentCode{Type: &tg.AuthSentCodeTypeCall{Length: 5}},
			wantSub:  "calling you",
		},
		{
			name:     "nil sent code",
			sentCode: nil,
			wantSub:  "login code",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := FormatSentCodeMessage(tc.sentCode)
			if !strings.Contains(got, tc.wantSub) {
				t.Fatalf("FormatSentCodeMessage(%v) = %q, want substring %q", tc.name, got, tc.wantSub)
			}
		})
	}
}

func TestRenderQRCode(t *testing.T) {
	out, err := RenderQRCode("tg://login?token=dGVzdC10b2tlbg==")
	if err != nil {
		t.Fatalf("RenderQRCode returned error: %v", err)
	}
	if !strings.Contains(out, "\033[30;47m") {
		t.Fatalf("expected ANSI black-on-white styling in QR output")
	}
	if !strings.ContainsAny(out, "█▀▄") {
		t.Fatalf("expected Unicode half-block modules in QR output")
	}
}

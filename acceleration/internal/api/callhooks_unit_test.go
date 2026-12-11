package api

import (
	"testing"
)

func TestExtractPhoneCallerRequiresSIPParticipant(t *testing.T) {
	var videoOnly callEvent
	videoOnly.Call.Session = &struct {
		Participants []callParticipant `json:"participants"`
	}{
		Participants: []callParticipant{
			{UserSessionID: "u1", User: struct {
				ID string `json:"id"`
			}{ID: "regular-video-user"}},
		},
	}
	if got := extractPhoneCaller(videoOnly); got.number != "" {
		t.Fatalf("expected no phone caller for regular video participant, got %+v", got)
	}

	var withSIP callEvent
	withSIP.Call.Session = &struct {
		Participants []callParticipant `json:"participants"`
	}{
		Participants: []callParticipant{
			{UserSessionID: "s1", User: struct {
				ID string `json:"id"`
			}{ID: "sip-+15550001111"}},
		},
	}
	if got := extractPhoneCaller(withSIP); got.number != "+15550001111" {
		t.Fatalf("expected +15550001111 for SIP phone participant, got %+v", got)
	}
}

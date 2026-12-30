package channelbridge

import (
	"testing"

	"github.com/stretchr/testify/require"

	bridgetasks "github.com/GetStream/Vision-Agents/acceleration/internal/channelbridge/tasks"
)

// The statuses as Meta's reference writes them
// (https://developers.facebook.com/documentation/business-messaging/whatsapp/webhooks/reference/messages/status):
// a failed one carries errors[] as objects with an integer code.
func TestWhatsAppStatusesAreReadFromEveryChange(t *testing.T) {
	body := []byte(`{"object":"whatsapp_business_account","entry":[
		{"id":"1","changes":[{"field":"messages","value":{"messaging_product":"whatsapp","statuses":[
			{"id":"wamid.a","status":"sent","timestamp":"1751142880","recipient_id":"16505551234"},
			{"id":"wamid.a","status":"delivered","timestamp":"1751142881","recipient_id":"16505551234"}]}}]},
		{"id":"2","changes":[{"field":"messages","value":{"statuses":[
			{"id":"wamid.b","status":"read","timestamp":"1751142882","recipient_id":"16505551234","biz_opaque_callback_data":"ticket-7"},
			{"id":"wamid.c","status":"failed","timestamp":"1751142888","recipient_id":"16505551234","errors":[
				{"code":131049,"title":"This message was not delivered to maintain healthy ecosystem engagement.",
				 "message":"This message was not delivered to maintain healthy ecosystem engagement.",
				 "error_data":{"details":"In order to maintain a healthy ecosystem engagement, the message failed to be delivered."},
				 "href":"/documentation/business-messaging/whatsapp/support/error-codes"}]}]}}]}]}`)

	require.Equal(t, []bridgetasks.Status{
		{WAMID: "wamid.a", Status: "sent", At: 1751142880},
		{WAMID: "wamid.a", Status: "delivered", At: 1751142881},
		{WAMID: "wamid.b", Status: "read", At: 1751142882, CallbackData: "ticket-7"},
		{WAMID: "wamid.c", Status: "failed", At: 1751142888, ErrorCode: 131049,
			ErrorTitle: "This message was not delivered to maintain healthy ecosystem engagement."},
	}, whatsAppStatuses(body))
}

// A status the bridge does not rank, such as played, or one with no id, moves nothing; a body
// that is no JSON, or holds messages only, has no status.
func TestWhatsAppStatusesSkipWhatTheBridgeDoesNotRank(t *testing.T) {
	require.Nil(t, whatsAppStatuses([]byte(`{"entry":[{"changes":[{"value":{"statuses":[
		{"id":"wamid.a","status":"played","timestamp":"1751142880"},
		{"status":"read","timestamp":"1751142880"}]}}]}]}`)))
	require.Nil(t, whatsAppStatuses([]byte(`{"entry":[{"changes":[{"value":{"messages":[{"id":"wamid.in","type":"text"}]}}]}]}`)))
	require.Nil(t, whatsAppStatuses([]byte(`not json`)))
}

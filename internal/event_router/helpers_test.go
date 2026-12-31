package event_router

import "testing"

func TestChannelPhoneNumberID(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		props map[string]string
		want  string
	}{
		{
			name:  "meta phone number id",
			props: map[string]string{"whatsapp.account": "1414600485076483", "whatsapp.number": "+52 1 55 1045 3089"},
			want:  "1414600485076483",
		},
		{
			name:  "infobip number",
			props: map[string]string{"whatsapp.number": "447860099299"},
			want:  "447860099299",
		},
		{
			name:  "single number gateway",
			props: map[string]string{"externalChatID": "380501234567"},
			want:  "",
		},
		{
			name:  "no props",
			props: nil,
			want:  "",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := ChannelPhoneNumberID(tt.props); got != tt.want {
				t.Errorf("ChannelPhoneNumberID() = %q, want %q", got, tt.want)
			}
		})
	}
}

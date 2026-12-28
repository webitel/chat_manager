package webhooks

type WebHook struct {
	// Callback URL
	URL string
	// Verify token string
	Token string

	Subscriptions
}
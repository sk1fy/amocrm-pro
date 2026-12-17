// Package oauthcallback keeps routing and rate limiting consistent for amoCRM callbacks.
package oauthcallback

import (
	"net/url"

	wire "github.com/sk1fy/amocrm-pro/internal/platformlifecycle"
)

// Kind identifies the callback shape only. The service must still verify the
// integration, claim the one-use code and redeem it with amoCRM.
type Kind string

const (
	KindState   Kind = wire.OAuthSourceState
	KindWidget  Kind = wire.OAuthSourceFromWidget
	KindPrivate Kind = wire.OAuthSourcePrivate
)

// Classify is shared by the callback handler and the ingress limiter so both
// select the same bucket for state, from_widget, and private install requests.
func Classify(q url.Values) Kind {
	if PrivateInstall(q) {
		return KindPrivate
	}
	if len(q["state"]) <= 1 && q.Get("state") == "" && q.Has("from_widget") {
		return KindWidget
	}
	return KindState
}

// PrivateInstall identifies the callback shape only. The service must still
// verify the integration, claim the one-use code and redeem it with amoCRM.
func PrivateInstall(q url.Values) bool {
	return len(q["state"]) == 1 && q.Get("state") == "false" &&
		len(q["platform"]) == 1 && q.Get("platform") == "1" && !q.Has("from_widget") &&
		len(q["client_id"]) == 1 && len(q["referer"]) == 1 && len(q["code"]) == 1
}

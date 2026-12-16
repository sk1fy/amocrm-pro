// Package oauthcallback keeps routing and rate limiting consistent for amoCRM callbacks.
package oauthcallback

import "net/url"

// PrivateInstall identifies the callback shape only. The service must still
// verify the integration, claim the one-use code and redeem it with amoCRM.
func PrivateInstall(q url.Values) bool {
	return len(q["state"]) == 1 && q.Get("state") == "false" &&
		len(q["platform"]) == 1 && q.Get("platform") == "1" && !q.Has("from_widget") &&
		len(q["client_id"]) == 1 && len(q["referer"]) == 1 && len(q["code"]) == 1
}

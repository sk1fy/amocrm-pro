package oauthcallback

import (
	"net/url"
	"testing"
)

func TestClassifyCallbackShapes(t *testing.T) {
	for _, test := range []struct {
		name  string
		query string
		want  Kind
	}{
		{"ordinary state", "state=abc&code=x", KindState},
		{"from widget", "from_widget=1&client_id=c&code=x&referer=fixture.amocrm.ru", KindWidget},
		{"empty state from widget", "state=&from_widget=1&client_id=c&code=x", KindWidget},
		{"private", "state=false&platform=1&client_id=c&code=x&referer=fixture.amocrm.ru", KindPrivate},
		{"private wrong platform", "state=false&platform=2&client_id=c&code=x&referer=fixture.amocrm.ru", KindState},
		{"private with from widget", "state=false&platform=1&from_widget=1&client_id=c&code=x&referer=fixture.amocrm.ru", KindState},
		{"duplicate state stays state", "state=&state=&from_widget=1&client_id=c&code=x", KindState},
		{"stated widget stays state", "state=real&from_widget=1&client_id=c&code=x", KindState},
	} {
		t.Run(test.name, func(t *testing.T) {
			q, err := url.ParseQuery(test.query)
			if err != nil {
				t.Fatal(err)
			}
			if got := Classify(q); got != test.want {
				t.Fatalf("Classify = %q, want %q", got, test.want)
			}
			if bool(PrivateInstall(q)) != (test.want == KindPrivate) {
				t.Fatal("PrivateInstall disagrees with Classify")
			}
		})
	}
}

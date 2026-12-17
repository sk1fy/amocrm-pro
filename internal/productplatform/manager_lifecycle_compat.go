package productplatform

import (
	"encoding/json"
	"net/http"
	"slices"
)

// Manager clients validate the complete response against their pinned schema.
// Keep the stored receipt and snapshot canonical. Only project at the HTTP edge.
func managerLifecycleEnabled(r *http.Request, env managerEnvelope) bool {
	return env.Actor.Grants["clients.read"] && singleManagerHeader(r.Header, "X-Platform-Widget-Lifecycle") == "1"
}

func legacyManagerFields(body []byte) (json.RawMessage, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil {
		return nil, err
	}
	for _, key := range []string{
		"free_widget_profile", "widget_license",
		"widget_version_observed_at", "first_installed_at", "last_connected_at",
		"disconnect_received_at", "reinstall_count", "observed_at", "disconnect",
	} {
		delete(fields, key)
	}
	return json.Marshal(fields)
}

func writeManagerLifecycleOutcome(w http.ResponseWriter, r *http.Request, env managerEnvelope, outcome managerOutcome) {
	if outcome.status == http.StatusOK && !managerLifecycleEnabled(r, env) {
		body, err := legacyManagerFields(outcome.body)
		if err != nil {
			writeManagerStoreError(w, env.RequestID, err)
			return
		}
		outcome.body = body
	}
	writeManagerOutcome(w, outcome)
}

func writeManagerInstallations(w http.ResponseWriter, r *http.Request, env managerEnvelope, page installationPage) {
	// A cursor created before the upgrade may still contain legacy rows.
	// Never turn a missing observation into year 1 or a fabricated count of zero.
	legacySnapshot := slices.ContainsFunc(page.Items, func(item managerInstallation) bool {
		return item.ObservedAt.IsZero()
	})
	if managerLifecycleEnabled(r, env) && !legacySnapshot {
		writeLifecycleJSON(w, http.StatusOK, page)
		return
	}
	legacy := struct {
		installationPage
		Items []json.RawMessage `json:"items"`
	}{installationPage: page, Items: make([]json.RawMessage, len(page.Items))}
	for i := range page.Items {
		raw, err := json.Marshal(page.Items[i])
		if err == nil {
			legacy.Items[i], err = legacyManagerFields(raw)
		}
		if err != nil {
			writeManagerStoreError(w, env.RequestID, err)
			return
		}
	}
	writeLifecycleJSON(w, http.StatusOK, legacy)
}

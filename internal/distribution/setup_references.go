package distribution

import (
	"context"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/sk1fy/amocrm-pro/internal/integration/amocrm"
)

// The directory and timezone can fail independently. A nil slice is an unknown
// directory. A successful empty slice means the account has no active users.
type setupSources struct {
	ActiveUserIDs []string `json:"activeUserIds"`
	Timezone      *string  `json:"timezone"`
}

func readSetupSources(ctx context.Context, crm CRM, b Binding) setupSources {
	// Leave room for both service hops and permission checks within the outer
	// nine-second request, including when one of the CRM reads times out.
	budget, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	var out setupSources
	var wg sync.WaitGroup
	wg.Go(func() {
		zone, err := readAccountTimezone(budget, crm, b)
		if err != nil {
			logSourceUnavailable(ctx, "crm_timezone", err)
			return
		}
		out.Timezone = &zone
	})
	wg.Go(func() {
		users, err := crm.DistributionUsers(budget, b.InstallationID)
		if err != nil {
			logSourceUnavailable(ctx, "crm_users", err)
			return
		}
		active := make([]string, 0, len(users))
		for _, u := range users {
			if u.ID <= 0 || u.Rights.IsActive == nil {
				logSourceUnavailable(ctx, "crm_users", amocrm.ErrIncompleteResponse)
				return
			}
			if *u.Rights.IsActive {
				active = append(active, strconv.FormatInt(u.ID, 10))
			}
		}
		out.ActiveUserIDs = active
	})
	wg.Wait()
	return out
}

func (h *Handler) setupReferences(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	b, err := h.binding(r)
	if err == nil {
		err = h.Store.Require(ctx, b)
	}
	if err != nil {
		h.resultError(w, err)
		return
	}
	result := readSetupSources(ctx, h.CRM, b)
	if err = h.Store.Require(ctx, b); err != nil {
		h.resultError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	write(w, 200, result)
}

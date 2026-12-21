package productplatform

import (
	"context"
	"errors"
	"io"
	"mime"
	"net/http"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	wire "github.com/sk1fy/amocrm-pro/internal/platformlifecycle"
)

// The authenticated BFF supplies identity, verified phones and plan from its
// own database. Employee grants never serve as a partner identity.
type partnerRequest struct {
	Request, Partner, Episode, Key                        uuid.UUID
	Phones                                                []string
	Pro, IncludeAdmins, InventorySnapshot, NoticeSnapshot bool
	Active, Approved                                      bool
	Action                                                string
	Price                                                 int64
}

func parsePartnerRequest(w http.ResponseWriter, r *http.Request) (partnerRequest, error) {
	var p partnerRequest
	var err error
	p.Request, err = managerUUID(singleManagerHeader(r.Header, "X-Request-ID"))
	media, _, _ := mime.ParseMediaType(singleManagerHeader(r.Header, "Content-Type"))
	if err != nil || media != "application/json" || r.URL.RawQuery != "" {
		return p, errManagerInput
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 4096))
	var partner, episode, order string
	fields := map[string]any{"active": &p.Active, "approved": &p.Approved, "partner_id": &partner, "phones": &p.Phones, "pro": &p.Pro, "action": &p.Action, "episode_id": &episode, "order_id": &order, "price_rub": &p.Price}
	if r.URL.Path == managerPath+"partner/scope" {
		fields["include_admins"] = &p.IncludeAdmins
		fields["inventory_snapshot"] = &p.InventorySnapshot
		fields["notice_snapshot"] = &p.NoticeSnapshot
	}
	if err != nil || readManagerObject(raw, fields) != nil || fields["pro"] != nil {
		return p, errManagerInput
	}
	p.Partner, err = managerUUID(partner)
	if err != nil {
		return p, errManagerInput
	}
	if !validPartnerPhones(p.Phones) {
		return p, errManagerInput
	}
	if r.URL.Path == managerPath+"partner/scope" {
		if (p.NoticeSnapshot && p.IncludeAdmins) || (p.InventorySnapshot && (!p.Pro || p.IncludeAdmins)) || p.Action != "read" || fields["episode_id"] == nil || fields["order_id"] == nil || fields["price_rub"] == nil || fields["approved"] == nil {
			return p, errManagerInput
		}
		return p, nil
	}
	p.Episode, err = managerUUID(episode)
	if err != nil {
		return p, errManagerInput
	}
	p.Key, err = managerUUID(singleManagerHeader(r.Header, "Idempotency-Key"))
	if err != nil {
		return p, errManagerInput
	}
	if p.Action != "subscription" && fields["active"] == nil {
		return p, errManagerInput
	}
	switch p.Action {
	case "subscription":
		if fields["active"] != nil || len(fields) != 3 {
			return p, errManagerInput
		}
	case "purchase":
		id, err := managerUUID(order)
		if err != nil || id != p.Key || p.Price <= 0 {
			return p, errManagerInput
		}
	case "trial":
		if len(fields) != 4 {
			return p, errManagerInput
		}
	default:
		return p, errManagerInput
	}
	return p, nil
}

func (m managerHTTP) partner(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	p, err := parsePartnerRequest(w, r)
	if err != nil {
		writeManagerError(w, 400, "validation_failed", p.Request, 0)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	var rejected bool
	var result any = map[string]bool{"ok": true}
	opts := pgx.TxOptions{}
	if p.Action == "read" {
		opts.IsoLevel = pgx.RepeatableRead
	}
	err = pgx.BeginTxFunc(ctx, m.store.pool, opts, func(tx pgx.Tx) error {
		if p.Action == "read" {
			if err := verifyPartnerDirectory(ctx, tx, p); err != nil {
				return err
			}
			scope, err := readPartnerScope(ctx, tx, p)
			result = scope
			return err
		}
		if p.Action == "subscription" {
			return grantPartnerSubscription(ctx, tx, p)
		}
		err := applyPartnerExtension(ctx, tx, p)
		if errors.Is(err, errPurchaseRejected) {
			rejected = true
			return nil
		}
		return err
	})
	switch {
	case rejected && err == nil:
		writeManagerError(w, 422, "purchase_rejected", p.Request, 0)
	case errors.Is(err, errManagerInput):
		writeManagerError(w, 422, "renewal_unavailable", p.Request, 0)
	case err != nil:
		writeManagerStoreError(w, p.Request, err)
	default:
		writeLifecycleJSON(w, 200, result)
	}
}

func validPartnerPhones(phones []string) bool {
	if len(phones) < 1 || len(phones) > 4 {
		return false
	}
	slices.Sort(phones)
	for i, phone := range phones {
		normalized, err := wire.ContactPhone(phone)
		if err != nil || normalized != phone || (i > 0 && phones[i-1] == phone) {
			return false
		}
	}
	return true
}

// Old or absent registrations are not evidence that a number is unclaimed.
func verifyPartnerDirectory(ctx context.Context, tx pgx.Tx, p partnerRequest) error {
	var matches bool
	err := tx.QueryRow(ctx, `SELECT EXISTS(
 SELECT FROM platform_manager.partner_plans WHERE partner_id=$1 AND phones=$2)
 AND NOT EXISTS(SELECT FROM platform_manager.partner_plans WHERE phones IS NULL)`, p.Partner, p.Phones).Scan(&matches)
	if err == nil && !matches {
		return errManagerConflict
	}
	return err
}

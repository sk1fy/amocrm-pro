package distribution

import (
	"encoding/json"
	"net/http"

	"github.com/google/uuid"
)

type setupCall struct {
	widgetSubject
	BindingID uuid.UUID  `json:"bindingId"`
	Revision  int64      `json:"bindingRevision"`
	GroupID   *uuid.UUID `json:"groupId,omitempty"`
	RuleID    *uuid.UUID `json:"ruleId,omitempty"`
}

func (h *Handler) widgetSetup(w http.ResponseWriter, r *http.Request) {
	q, e := widgetQuery(r, "groupId", "ruleId")
	if e != nil {
		fail(w, 400, "validation_failed")
		return
	}
	var in setupCall
	for k, v := range q {
		id, e := uuid.Parse(v[0])
		if e != nil || id == uuid.Nil {
			fail(w, 400, "validation_failed")
			return
		}
		if k == "groupId" {
			in.GroupID = &id
		} else {
			in.RuleID = &id
		}
	}
	if h.CompanyStatus == nil {
		h.resultError(w, ErrUnavailable)
		return
	}
	b, p, e := h.widgetBinding(r)
	if e != nil {
		h.resultError(w, e)
		return
	}
	ctx := r.Context()
	admin, e := h.currentCRMAdmin(ctx, p)
	if e != nil {
		h.resultError(w, e)
		return
	}
	if !admin {
		h.resultError(w, ErrDenied)
		return
	}
	in.widgetSubject = signedSubject(p, b.CompanyID, true)
	in.BindingID, in.Revision = b.ID, b.Revision
	status, body, e := h.teamWidgetCall(ctx, b, "/internal/v1/distribution/widget-setup", in)
	if !h.widgetCallSucceeded(w, status, e) {
		return
	}
	var result struct {
		MappingSync string `json:"mappingSync"`
	}
	if json.Unmarshal(body, &result) != nil || (result.MappingSync != "confirmed" && result.MappingSync != "pending") {
		h.resultError(w, ErrUnavailable)
		return
	}
	if result.MappingSync == "confirmed" {
		allowed, e := h.localAccess(ctx, b, p, 0)
		if e != nil {
			h.resultError(w, e)
			return
		}
		if !allowed {
			h.resultError(w, ErrDenied)
			return
		}
	}
	if e = h.Store.Require(ctx, b); e != nil {
		h.resultError(w, e)
		return
	}
	admin, e = h.currentCRMAdmin(ctx, p)
	if e != nil {
		h.resultError(w, e)
		return
	}
	if !admin {
		h.resultError(w, ErrDenied)
		return
	}
	write(w, 200, body)
}

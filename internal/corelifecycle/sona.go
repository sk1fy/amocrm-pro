package corelifecycle

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strconv"

	"github.com/google/uuid"
	"github.com/sk1fy/amocrm-pro/internal/sona"
)

type SonaClient struct {
	endpoint *url.URL
	http     *http.Client
}

func NewSonaClient(origin, identityDir string) (*SonaClient, error) {
	if identityDir == "" {
		return nil, errors.New("Sona delivery requires PLATFORM_CORE_IDENTITY_DIR")
	}
	u, h, err := platformClient(origin, identityDir, sona.InternalPath)
	if err != nil {
		return nil, err
	}
	return &SonaClient{endpoint: u, http: h}, nil
}

func (c *SonaClient) Close() {
	c.http.CloseIdleConnections()
}

func (c *SonaClient) SendSona(ctx context.Context, origin string, eventID uuid.UUID, body []byte) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint.String(), bytes.NewReader(body))
	if err != nil {
		return "", sona.ErrUnavailable
	}
	// Rebuild all headers, including the internal correlation ID. In particular,
	// never forward a browser's actor, bearer, query parameters or cookies.
	req.Header.Set("Origin", origin)
	req.Header.Set("Content-Type", "application/json")
	var receipt sona.Receipt
	if err = c.request(req, http.StatusAccepted, &receipt); err != nil {
		return "", err
	}
	if receipt.EventID != eventID {
		return "", sona.ErrUnavailable
	}
	switch receipt.Result {
	case "accepted", "duplicate", "stale":
		return receipt.Result, nil
	default:
		return "", sona.ErrUnavailable
	}
}

func (c *SonaClient) SonaStatus(ctx context.Context, accountID int64) (sona.Status, error) {
	u := *c.endpoint
	u.Path = sona.StatusPath
	if accountID > 0 {
		u.RawQuery = "account_id=" + strconv.FormatInt(accountID, 10)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return sona.Status{}, sona.ErrUnavailable
	}
	var status sona.Status
	err = c.request(req, http.StatusOK, &status)
	return status, err
}

func (c *SonaClient) request(req *http.Request, expected int, dst any) error {
	req.Header.Set("X-Request-ID", uuid.NewString())
	response, err := c.http.Do(req)
	if err != nil {
		return sona.ErrUnavailable
	}
	defer response.Body.Close()
	media, _, err := mime.ParseMediaType(response.Header.Get("Content-Type"))
	if err != nil || media != "application/json" {
		return sona.ErrUnavailable
	}
	const limit = 4096
	raw, err := io.ReadAll(io.LimitReader(response.Body, limit+1))
	if err != nil || len(raw) > limit {
		return sona.ErrUnavailable
	}
	if response.StatusCode != expected {
		var problem struct {
			Error struct {
				Code string `json:"code"`
			} `json:"error"`
		}
		if json.Unmarshal(raw, &problem) != nil {
			return sona.ErrUnavailable
		}
		allowed := map[int]error{
			http.StatusBadRequest: sona.ErrInvalidRequest, http.StatusForbidden: sona.ErrForbidden,
			http.StatusConflict: sona.ErrConflict, http.StatusRequestEntityTooLarge: sona.ErrTooLarge,
			http.StatusUnprocessableEntity: sona.ErrInvalidEvent, http.StatusTooManyRequests: sona.ErrRateLimited,
		}
		if mapped := allowed[response.StatusCode]; mapped != nil && mapped.Error() == problem.Error.Code {
			return mapped
		}
		return sona.ErrUnavailable
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if decoder.Decode(dst) != nil || decoder.Decode(new(any)) != io.EOF {
		return sona.ErrUnavailable
	}
	return nil
}

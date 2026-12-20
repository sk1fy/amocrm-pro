package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"time"

	"github.com/sk1fy/amocrm-pro/internal/corelifecycle"
	"github.com/sk1fy/amocrm-pro/internal/integration/amocrm"
	"github.com/sk1fy/amocrm-pro/internal/oauth"
	"github.com/sk1fy/amocrm-pro/internal/platform/config"
	"github.com/sk1fy/amocrm-pro/internal/platform/cryptox"
	"github.com/sk1fy/amocrm-pro/internal/platform/postgres"
	"golang.org/x/time/rate"
)

func recoverWidgets(args []string, in io.Reader, out io.Writer) error {
	apply := len(args) == 1 && args[0] == "--apply"
	if len(args) > 0 && !apply {
		return errors.New("usage: integrations recover-widgets [--apply] < grants.jsonl")
	}
	cfg, err := config.LoadOperator()
	if err != nil {
		return errors.New("invalid operator configuration")
	}
	keys, err := cryptox.ParseKeyRing(cfg.EncryptionKeys, cfg.EncryptionKeyVersion)
	if err != nil {
		return errors.New("invalid keyring")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Hour)
	defer cancel()
	pool, err := postgres.Open(ctx, cfg.DatabaseURL, cfg.ServiceName, 1)
	if err != nil {
		return errors.New("operator database unavailable")
	}
	defer pool.Close()
	store := oauth.NewStore(pool, keys)
	if apply {
		catalog, err := corelifecycle.NewCatalogClient(os.Getenv("PLATFORM_ACTIVATION_ORIGIN"), os.Getenv("PLATFORM_CORE_IDENTITY_DIR"))
		if err != nil {
			return errors.New("catalog unavailable")
		}
		defer catalog.Close()
		store.SetInstallPolicy(catalog.AllowsNewInstallation)
		store.SetLegacyCheck(catalog.CheckLegacy)
	}
	gateway := oauth.NewGateway(amocrm.NewOAuthClient(&http.Client{Timeout: 10 * time.Second, Transport: limitedTransport{rate.NewLimiter(3, 1)}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}))
	scan := bufio.NewScanner(in)
	enc := json.NewEncoder(out)
	failed := false
	for n := 1; scan.Scan(); n++ {
		var g oauth.LegacyGrant
		if json.Unmarshal(scan.Bytes(), &g) != nil {
			return errors.New("invalid recovery input")
		}
		row, stop := context.WithTimeout(ctx, 30*time.Second)
		status, err := store.RecoverLegacy(row, gateway, g, apply)
		stop()
		if err != nil || status == "invalid" || (apply && status != "staged" && status != "existing") {
			failed = true
		}
		if err := enc.Encode(map[string]any{"row": n, "result": status}); err != nil {
			return err
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
	}
	if scan.Err() != nil || failed {
		return errors.New("recovery incomplete; check row statuses")
	}
	return nil
}

type limitedTransport struct{ limit *rate.Limiter }

func (l limitedTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if err := l.limit.Wait(r.Context()); err != nil {
		return nil, err
	}
	return http.DefaultTransport.RoundTrip(r)
}

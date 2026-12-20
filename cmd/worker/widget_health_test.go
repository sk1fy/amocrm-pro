package main

import (
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/sk1fy/amocrm-pro/internal/testkit"
)

func TestWidgetHealthSample(t *testing.T) {
	pool := testkit.Postgres(t)
	testkit.Reset(t, pool)
	states := prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "sample"}, []string{"product", "reason"})
	if err := sampleWidgetHealth(t.Context(), pool, states); err != nil {
		t.Fatal(err)
	}
	if n := testutil.CollectAndCount(states); n != 15 {
		t.Fatalf("series: %d", n)
	}
}

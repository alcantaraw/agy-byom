package server

import (
	"testing"

	"agy-byom/internal/config"
	"agy-byom/internal/protocol"
	"agy-byom/internal/router"
)

func hiddenPoolConfig() config.Config {
	return config.Config{
		Providers: []config.ProviderConfig{{
			ID:       "pool",
			Name:     "Pool",
			Enabled:  true,
			API:      "anthropic-messages",
			BaseURL:  "https://upstream.example.com",
			AuthType: "apiKey",
			APIKey:   config.NewSecret("sk-redacted"),
			Models: []config.ModelConfig{
				{
					ID: "model-x", Alias: "model-x", Name: "Model X", Enabled: true,
					ContextWindow: 1000000, MaxTokens: 65536,
				},
				{
					ID: "model-x-alias", Alias: "model-x-alias", Name: "Model X Alias", Enabled: true,
					Hidden: true, ContextWindow: 1000000, MaxTokens: 65536,
				},
			},
		}},
		Routing: config.RoutingConfig{
			FallbackEnabled: true,
			FallbackOrder:   []string{"pool/model-x-alias", "pool/model-x"},
		},
	}
}

// A hidden model must not be planned into the Antigravity catalog.
func TestPlanBYOMCatalogModelsSkipsHidden(t *testing.T) {
	plans := planBYOMCatalogModels(hiddenPoolConfig(), false, map[string]bool{})
	if len(plans) != 1 {
		t.Fatalf("expected 1 planned catalog model, got %d", len(plans))
	}
	if plans[0].model.ID != "model-x" {
		t.Fatalf("expected the visible model to be planned, got %q", plans[0].model.ID)
	}
}

// A hidden model must stay resolvable, otherwise fallbackOrder loses the slot.
func TestHiddenModelStaysRoutable(t *testing.T) {
	index := router.NewModelIndex(hiddenPoolConfig())
	target, ok := index.ResolveExplicit("pool/model-x-alias")
	if !ok {
		t.Fatal("hidden model must remain resolvable for fallbackOrder")
	}
	if target.Model.ID != "model-x-alias" {
		t.Fatalf("unexpected resolved model %q", target.Model.ID)
	}
}

func TestShouldFallbackOnStatus(t *testing.T) {
	tests := []struct {
		name     string
		statuses []string
		status   int
		want     bool
	}{
		{"default 429", nil, 429, true},
		{"default 408", nil, 408, true},
		{"default 402", nil, 402, false},
		{"default 400", nil, 400, false},
		{"default 403", nil, 403, false},
		{"default 404", nil, 404, false},
		{"transport error", nil, 0, true},
		{"5xx always", nil, 503, true},
		{"configured 402", []string{"402"}, 402, true},
		{"configured 400", []string{"400"}, 400, true},
		{"configured 403", []string{"403"}, 403, true},
		{"configured 404", []string{"404"}, 404, true},
		{"class 4xx", []string{"4xx"}, 418, true},
		{"class 5xx", []string{"5xx"}, 503, true},
		{"any", []string{"any"}, 400, true},
		{"explicit list excludes 429", []string{"402"}, 429, false},
		{"explicit list excludes 400", []string{"402"}, 400, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := shouldFallbackOnStatus(config.RoutingConfig{FallbackOnStatuses: tc.statuses}, tc.status, nil)
			if got != tc.want {
				t.Fatalf("status %d with %v: got %v, want %v", tc.status, tc.statuses, got, tc.want)
			}
		})
	}
}

// Context-budget overflow onto a larger fallback must survive an empty policy.
func TestShouldFallbackOnContextBudgetOverflow(t *testing.T) {
	if !shouldFallbackOnStatus(config.RoutingConfig{}, 400, protocol.ErrContextBudgetExceeded) {
		t.Fatal("context budget overflow must fall over even with an empty policy")
	}
}

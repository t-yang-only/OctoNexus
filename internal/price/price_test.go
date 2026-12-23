package price

import (
	"math"
	"testing"

	"github.com/bestruirui/octopus/internal/model"
)

func TestParseModelsDevNormalizesDeepSeekSuffixes(t *testing.T) {
	body := []byte(`{
		"deepseek": {"models": {
			"deepseek-flash": {
				"id": "deepseek-flash",
				"name": "DeepSeek V4.1 Flash 1214",
				"family": "deepseek-flash",
				"modalities": {"output": ["text"]},
				"cost": {"input": 0.15, "output": 0.6, "cache_read": 0.003}
			},
			"deepseek-v4-pro": {
				"id": "deepseek-v4-pro",
				"name": "DeepSeek V4 Pro",
				"family": "deepseek-pro",
				"modalities": {"output": ["text"]},
				"cost": {"input": 0.66, "output": 1.98, "cache_read": 0.022}
			}
		}},
		"meta": {"models": {
			"muse-wonder-1.0": {
				"id": "muse-wonder-1.0",
				"name": "Muse Wonder",
				"family": "muse-wonder",
				"modalities": {"output": ["text"]},
				"cost": {"input": 4, "output": 20, "cache_read": 0.2}
			}
		}},
		"alibaba": {"models": {
			"deepseek-flash": {
				"id": "deepseek-flash",
				"name": "DeepSeek Flash",
				"family": "deepseek-flash",
				"modalities": {"output": ["text"]},
				"cost": {"input": 9, "output": 9}
			}
		}}
	}`)
	prices, err := parseModelsDev(body)
	if err != nil {
		t.Fatalf("parseModelsDev: %v", err)
	}
	for _, name := range []string{
		"deepseek-flash",
		"deepseek-flash-1017",
		"deepseek-flash-1214",
		"deepseek-v4.1-flash-1214",
		"deepseek-v4.1-flash-1017",
		"deepseek-flash-1214-uncensored",
		"openrouter/deepseek/deepseek-flash-1214:free",
	} {
		price, ok := lookupPriceTier(prices, name)
		if !ok {
			t.Fatalf("missing price for %s", name)
		}
		if math.Abs(price.Input-0.15) > 1e-9 || math.Abs(price.Output-0.6) > 1e-9 || math.Abs(price.CacheRead-0.003) > 1e-9 {
			t.Fatalf("%s got %+v, want official deepseek-flash price", name, price)
		}
	}
	if price, ok := lookupPriceTier(prices, "deepseek-v4-pro-0813"); !ok || math.Abs(price.Input-0.66) > 1e-9 {
		t.Fatalf("deepseek-v4-pro-0813 got %+v ok=%v", price, ok)
	}
	if price, ok := lookupPriceTier(prices, "muse-wonder-1.0"); !ok || math.Abs(price.Input-4) > 1e-9 {
		t.Fatalf("muse-wonder-1.0 got %+v ok=%v", price, ok)
	}
	// Third-party model hosted by another developer must not override official pricing.
	if price, ok := lookupPriceTier(prices, "deepseek-flash-1214"); !ok || price.Input != 0.15 {
		t.Fatalf("official deepseek price was overridden: %+v ok=%v", price, ok)
	}
}

func TestSourcePriorityAndFallbacks(t *testing.T) {
	official := map[string]model.LLMPrice{
		"deepseek-flash":      {Input: 0.15, Output: 0.6, CacheRead: 0.003},
		"deepseek-v4.1-flash": {Input: 0.15, Output: 0.6, CacheRead: 0.003},
	}
	openrouter := map[string]model.LLMPrice{
		"deepseek-v4.1-flash-1017": {Input: 0.098, Output: 0.294, CacheRead: 0.00294},
		"only-openrouter":          {Input: 1, Output: 2},
	}
	price, ok := lookupPriceTier(official, "deepseek-v4.1-flash-1017")
	if !ok || math.Abs(price.Input-0.15) > 1e-9 {
		t.Fatalf("official normalized match should win: %+v ok=%v", price, ok)
	}
	price, ok = lookupPriceTier(openrouter, "deepseek-v4.1-flash-1017")
	if !ok || math.Abs(price.Input-0.098) > 1e-9 {
		t.Fatalf("openrouter fallback price: %+v ok=%v", price, ok)
	}
	if _, ok := lookupPriceTier(official, "only-openrouter"); ok {
		t.Fatal("official tier should not match openrouter-only model")
	}
	if _, ok := lookupPriceTier(openrouter, "only-openrouter"); !ok {
		t.Fatal("openrouter tier should match its own model")
	}
}

func TestParseOpenRouter(t *testing.T) {
	body := []byte(`{"data": [
		{"id": "deepseek/deepseek-v4.1-flash-1017", "name": "DeepSeek: DeepSeek V4.1 Flash 1017",
		 "pricing": {"prompt": "0.000000098", "completion": "0.000000294", "input_cache_read": "0.00000000294"},
		 "architecture": {"output_modalities": ["text"]}},
		{"id": "deepseek/deepseek-v4.1-flash-1017:batch", "name": "batch",
		 "pricing": {"prompt": "0.000000035", "completion": "0.000000149"}},
		{"id": "black-forest-labs/flux", "name": "Flux",
		 "pricing": {"prompt": "0.000001", "completion": "0.000001"},
		 "architecture": {"output_modalities": ["image"]}}
	]}`)
	prices, err := parseOpenRouter(body)
	if err != nil {
		t.Fatalf("parseOpenRouter: %v", err)
	}
	price, ok := prices["deepseek-v4.1-flash-1017"]
	if !ok {
		t.Fatal("missing openrouter model")
	}
	if math.Abs(price.Input-0.098) > 1e-9 || math.Abs(price.Output-0.294) > 1e-9 || math.Abs(price.CacheRead-0.00294) > 1e-9 {
		t.Fatalf("unexpected openrouter price: %+v", price)
	}
	if _, ok := prices["deepseek-v4.1-flash-1017-batch"]; ok {
		t.Fatal("variant id should be skipped")
	}
	if _, ok := prices["flux"]; ok {
		t.Fatal("image model should be skipped")
	}
}

func TestParseLiteLLM(t *testing.T) {
	body := []byte(`{
		"sample_spec": {"mode": "chat"},
		"deepseek-flash": {
			"mode": "chat",
			"input_cost_per_token": 0.0000003,
			"output_cost_per_token": 0.0000012,
			"cache_read_input_token_cost": 0.000000006
		},
		"deepseek/deepseek-flash": {
			"mode": "chat",
			"input_cost_per_token": 0.0000009,
			"output_cost_per_token": 0.000009
		},
		"embed-model": {"mode": "embedding", "input_cost_per_token": 0.0000001}
	}`)
	prices, err := parseLiteLLM(body)
	if err != nil {
		t.Fatalf("parseLiteLLM: %v", err)
	}
	price, ok := prices["deepseek-flash"]
	if !ok {
		t.Fatal("missing litellm model")
	}
	if math.Abs(price.Input-0.3) > 1e-9 || math.Abs(price.Output-1.2) > 1e-9 || math.Abs(price.CacheRead-0.006) > 1e-9 {
		t.Fatalf("unexpected litellm price: %+v", price)
	}
	if _, ok := prices["embed-model"]; ok {
		t.Fatal("embedding model should be skipped")
	}
}

func TestSegmentPriceMatching(t *testing.T) {
	prices := map[string]model.LLMPrice{
		"gpt-4o":      {Input: 2.5, Output: 10, CacheRead: 1.25},
		"gpt-4o-mini": {Input: 0.15, Output: 0.6, CacheRead: 0.075},
	}
	if price, ok := lookupPriceTier(prices, "openai/gpt-4o-mini-2024"); !ok || math.Abs(price.Input-0.15) > 1e-9 {
		t.Fatalf("mini match: %+v ok=%v", price, ok)
	}
	if price, ok := lookupPriceTier(prices, "gpt-4o-2024-08-06"); !ok || math.Abs(price.Input-2.5) > 1e-9 {
		t.Fatalf("dated match: %+v ok=%v", price, ok)
	}
	if _, ok := lookupPriceTier(prices, "claude-3"); ok {
		t.Fatal("unrelated model should not match")
	}
}

func TestNormalizePriceKey(t *testing.T) {
	cases := map[string]string{
		"OpenRouter/DeepSeek/DeepSeek-Flash-1214:free": "deepseek-flash-1214",
		"~deepseek/deepseek-flash-latest":              "deepseek-flash-latest",
		"DeepSeek V4.1 Flash":                          "deepseek-v4.1-flash",
		"openai/gpt-4o_2024":                           "gpt-4o-2024",
	}
	for input, want := range cases {
		if got := normalizePriceKey(input); got != want {
			t.Fatalf("normalizePriceKey(%q) = %q, want %q", input, got, want)
		}
	}
}

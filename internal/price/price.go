package price

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/bestruirui/octopus/internal/model"
	"github.com/bestruirui/octopus/internal/rhttp"
	"github.com/charmbracelet/log"
)

const (
	modelsDevURL       = "https://models.dev/api.json"
	litellmURL         = "https://raw.githubusercontent.com/BerriAI/litellm/main/model_prices_and_context_window.json"
	openRouterURL      = "https://openrouter.ai/api/v1/models"
	priceSourceTimeout = 60 * time.Second
	priceMaxSourceSize = 64 * 1024 * 1024
	priceUserAgent     = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/91.0.4472.124 Safari/537.36"
)

// price tier order defines source priority: official vendor catalog first, then
// open-source model price catalogs. A higher-priority normalized/alias match
// always wins over a lower-priority exact match.
const (
	tierOfficial = iota
	tierLiteLLM
	tierOpenRouter
	tierCount
)

var (
	llmPriceLock  sync.RWMutex
	llmPriceTiers = [tierCount]map[string]model.LLMPrice{
		tierOfficial:   {},
		tierLiteLLM:    {},
		tierOpenRouter: {},
	}
	lastUpdateTime time.Time
)

type priceSource struct {
	name  string
	url   string
	tier  int
	parse func([]byte) (map[string]model.LLMPrice, error)
}

var priceSources = []priceSource{
	{name: "models.dev", url: modelsDevURL, tier: tierOfficial, parse: parseModelsDev},
	{name: "litellm", url: litellmURL, tier: tierLiteLLM, parse: parseLiteLLM},
	{name: "openrouter", url: openRouterURL, tier: tierOpenRouter, parse: parseOpenRouter},
}

// developerFamilies 定义研发商及其自研模型系列前缀；过滤托管平台上的第三方模型。
var developerFamilies = map[string][]string{
	"openai":           {"gpt", "o"},
	"anthropic":        {"claude"},
	"google":           {"gemini", "gemma", "lyria", "veo", "imagen", "nano-banana"},
	"deepseek":         {"deepseek"},
	"xai":              {"grok"},
	"alibaba":          {"qwen", "qvq", "wan"},
	"zhipuai":          {"glm", "cogview", "cogvideo"},
	"minimax":          {"minimax", "hailuo"},
	"moonshotai":       {"kimi", "moonshot"},
	"xiaomi":           {"mimo"},
	"stepfun":          {"step"},
	"cohere":           {"command", "aya", "north"},
	"perplexity":       {"sonar"},
	"mistral":          {"mistral", "ministral", "voxtral", "magistral", "devstral", "codestral", "pixtral"},
	"meta":             {"llama", "muse"},
	"nvidia":           {"nemotron"},
	"sensenova":        {"sensenova", "sensechat", "sensevideo"},
	"longcat":          {"longcat"},
	"inception":        {"mercury"},
	"volcengine":       {"seed", "doubao", "skylark"},
	"tencent-tokenhub": {"hy", "hunyuan"},
}

var priceSuffixes = []string{
	"-non-reasoning", "-preview", "-latest", "-thinking", "-reasoning",
	"-high", "-medium", "-low", "-minimal", "-xhigh", "-tiered",
	"-fast", "-ultrafast", "-highspeed", "-eco", "-im",
	"-abliterated", "-uncensored", "-free", "-beta", "-experimental", "-exp", "-dev", "-alpha",
}

// UpdateLLMPrice fetches and merges all authoritative open-source price catalogs.
// Sources are fetched concurrently; failures are isolated per source and the
// previous tier is retained when a source is unavailable.
func UpdateLLMPrice(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	type result struct {
		source priceSource
		prices map[string]model.LLMPrice
		err    error
	}
	results := make([]result, len(priceSources))
	var wg sync.WaitGroup
	for i, source := range priceSources {
		wg.Add(1)
		go func(i int, source priceSource) {
			defer wg.Done()
			body, err := fetchPriceSource(ctx, source.url)
			if err != nil {
				results[i] = result{source: source, err: err}
				return
			}
			prices, err := source.parse(body)
			if err == nil && len(prices) == 0 {
				err = errors.New("no models parsed")
			}
			results[i] = result{source: source, prices: prices, err: err}
		}(i, source)
	}
	wg.Wait()

	success := 0
	var failures []string
	for _, item := range results {
		if item.err != nil {
			log.Warnf("failed to fetch price source %s: %v", item.source.name, item.err)
			failures = append(failures, fmt.Sprintf("%s: %v", item.source.name, item.err))
			continue
		}
		success++
	}
	if success == 0 {
		return fmt.Errorf("failed to update LLM price: %s", strings.Join(failures, "; "))
	}

	llmPriceLock.Lock()
	for _, item := range results {
		if item.err == nil {
			llmPriceTiers[item.source.tier] = item.prices
		}
	}
	lastUpdateTime = time.Now()
	llmPriceLock.Unlock()
	return nil
}

func fetchPriceSource(ctx context.Context, url string) ([]byte, error) {
	reqCtx, cancel := context.WithTimeout(ctx, priceSourceTimeout)
	defer cancel()
	try := func(client *http.Client) ([]byte, error) {
		if client == nil {
			return nil, errors.New("http client unavailable")
		}
		req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, url, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("User-Agent", priceUserAgent)
		resp, err := client.Do(req)
		if err != nil {
			return nil, err
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("HTTP %s", resp.Status)
		}
		body, err := io.ReadAll(io.LimitReader(resp.Body, priceMaxSourceSize+1))
		if err != nil {
			return nil, err
		}
		if len(body) > priceMaxSourceSize {
			return nil, errors.New("response too large")
		}
		return body, nil
	}
	var directErr error
	if client, err := rhttp.Direct(); err == nil {
		body, err := try(client)
		if err == nil {
			return body, nil
		}
		directErr = err
	} else {
		directErr = err
	}
	proxyClient, err := rhttp.Proxy()
	if err != nil {
		return nil, fmt.Errorf("direct: %v; proxy: %v", directErr, err)
	}
	body, err := try(proxyClient)
	if err != nil {
		return nil, fmt.Errorf("direct: %v; proxy: %v", directErr, err)
	}
	return body, nil
}

// GetLastUpdateTime returns the last successful price catalog update time.
func GetLastUpdateTime() time.Time {
	llmPriceLock.RLock()
	defer llmPriceLock.RUnlock()
	return lastUpdateTime
}

// GetLLMPrice 根据已规范化的模型名返回价格；按权威来源优先级匹配，
// 支持日期/预览/思考等后缀归一化、展示名别名与连续分段匹配。
func GetLLMPrice(modelName string) *model.LLMPrice {
	name := strings.TrimSpace(modelName)
	if name == "" {
		return nil
	}
	llmPriceLock.RLock()
	defer llmPriceLock.RUnlock()
	for _, tier := range llmPriceTiers {
		if price, ok := lookupPriceTier(tier, name); ok {
			result := price
			return &result
		}
	}
	return nil
}

func lookupPriceTier(prices map[string]model.LLMPrice, rawName string) (model.LLMPrice, bool) {
	if len(prices) == 0 {
		return model.LLMPrice{}, false
	}
	key := normalizePriceKey(rawName)
	if key == "" {
		return model.LLMPrice{}, false
	}
	candidates := priceKeyCandidates(key)
	for _, candidate := range candidates {
		if price, ok := prices[candidate]; ok {
			return price, true
		}
	}
	for _, candidate := range candidates {
		if price, ok := segmentPriceMatch(prices, candidate); ok {
			return price, true
		}
	}
	return model.LLMPrice{}, false
}

func segmentPriceMatch(prices map[string]model.LLMPrice, name string) (model.LLMPrice, bool) {
	segments := strings.FieldsFunc(name, func(r rune) bool {
		return !(r >= 'a' && r <= 'z') && !(r >= '0' && r <= '9') && r != '.'
	})
	if len(segments) == 0 {
		return model.LLMPrice{}, false
	}
	matchedID := ""
	matchedCount := 0
	ambiguous := false
	for modelID, price := range prices {
		idSegments := strings.Split(modelID, "-")
		if len(idSegments) == 0 || len(idSegments) > len(segments) {
			continue
		}
		found := false
		for start := 0; start+len(idSegments) <= len(segments); start++ {
			match := true
			for i, segment := range idSegments {
				if segments[start+i] != segment {
					match = false
					break
				}
			}
			if !match {
				continue
			}
			found = true
			if len(idSegments) > matchedCount {
				matchedID = modelID
				matchedCount = len(idSegments)
				ambiguous = false
			} else if len(idSegments) == matchedCount {
				if prev, ok := prices[matchedID]; ok && prev != price {
					ambiguous = true
				}
			}
			break
		}
		if !found {
			continue
		}
	}
	if matchedCount == 0 || ambiguous {
		return model.LLMPrice{}, false
	}
	price, ok := prices[matchedID]
	return price, ok
}

func normalizePriceKey(raw string) string {
	value := strings.ToLower(strings.TrimSpace(raw))
	value = strings.TrimPrefix(value, "~")
	if index := strings.LastIndexByte(value, '/'); index >= 0 {
		value = value[index+1:]
	}
	if index := strings.IndexByte(value, ':'); index >= 0 {
		value = value[:index]
	}
	return normalizeSeparators(value)
}

func normalizeDisplayName(raw string) string {
	value := strings.ToLower(strings.TrimSpace(raw))
	value = strings.TrimPrefix(value, "~")
	if index := strings.IndexByte(value, ':'); index >= 0 {
		if rest := strings.TrimSpace(value[index+1:]); rest != "" {
			value = rest
		}
	}
	return normalizeSeparators(value)
}

func normalizeSeparators(value string) string {
	var builder strings.Builder
	lastDash := false
	for _, r := range value {
		if r == '_' || r == ' ' || r == '\t' || r == '\n' || r == '\r' || r == '/' || r == ':' || r == '-' {
			if builder.Len() > 0 && !lastDash {
				builder.WriteByte('-')
				lastDash = true
			}
			continue
		}
		builder.WriteRune(r)
		lastDash = false
	}
	return strings.Trim(builder.String(), "-")
}

func priceKeyCandidates(key string) []string {
	var candidates []string
	seen := make(map[string]struct{})
	add := func(value string) {
		if value == "" {
			return
		}
		if _, ok := seen[value]; ok {
			return
		}
		seen[value] = struct{}{}
		candidates = append(candidates, value)
		dash := strings.ReplaceAll(value, ".", "-")
		if dash != value {
			if _, ok := seen[dash]; !ok {
				seen[dash] = struct{}{}
				candidates = append(candidates, dash)
			}
		}
	}
	add(key)
	current := key
	for {
		next := stripOnePriceSuffix(current)
		if next == "" || next == current {
			break
		}
		add(next)
		current = next
	}
	return candidates
}

func stripOnePriceSuffix(key string) string {
	value := strings.TrimRight(key, "-")
	if value == "" {
		return ""
	}
	lower := strings.ToLower(value)
	for _, suffix := range priceSuffixes {
		if strings.HasSuffix(lower, suffix) && len(value) > len(suffix) {
			return strings.TrimRight(value[:len(value)-len(suffix)], "-")
		}
	}
	parts := strings.Split(value, "-")
	if len(parts) < 2 {
		return value
	}
	// Strip YYYY-MM-DD date suffix.
	if len(parts) >= 4 {
		year := parts[len(parts)-3]
		month := parts[len(parts)-2]
		day := parts[len(parts)-1]
		if len(year) == 4 && (strings.HasPrefix(year, "19") || strings.HasPrefix(year, "20")) &&
			isDigits(year) && isDigits(month) && isDigits(day) && len(month) <= 2 && len(day) <= 2 {
			return strings.Join(parts[:len(parts)-3], "-")
		}
	}
	last := parts[len(parts)-1]
	if isDigits(last) && len(last) >= 4 && len(last) <= 8 {
		return strings.Join(parts[:len(parts)-1], "-")
	}
	return value
}

func isDigits(value string) bool {
	if value == "" {
		return false
	}
	for _, r := range value {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func validPrice(price model.LLMPrice) bool {
	values := []float64{price.Input, price.Output, price.CacheRead, price.CacheWrite}
	for _, value := range values {
		if math.IsNaN(value) || math.IsInf(value, 0) || value < 0 {
			return false
		}
	}
	return true
}

func insertAliasCandidates(prices map[string]model.LLMPrice, key string, price model.LLMPrice) {
	for _, candidate := range priceKeyCandidates(key) {
		if _, exists := prices[candidate]; !exists {
			prices[candidate] = price
		}
	}
}

func insertDisplayAliases(prices map[string]model.LLMPrice, displayName string, price model.LLMPrice) {
	normalized := normalizeDisplayName(displayName)
	if normalized == "" {
		return
	}
	insertAliasCandidates(prices, normalized, price)
}

func parseModelsDev(body []byte) (map[string]model.LLMPrice, error) {
	var raw map[string]struct {
		Models map[string]struct {
			ID         string `json:"id"`
			Name       string `json:"name"`
			Family     string `json:"family"`
			Modalities struct {
				Output []string `json:"output"`
			} `json:"modalities"`
			Cost struct {
				Input      float64 `json:"input"`
				Output     float64 `json:"output"`
				CacheRead  float64 `json:"cache_read"`
				CacheWrite float64 `json:"cache_write"`
			} `json:"cost"`
		} `json:"models"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, fmt.Errorf("parse models.dev: %w", err)
	}
	providers := make([]string, 0, len(raw))
	for provider := range raw {
		if _, ok := developerFamilies[provider]; ok {
			providers = append(providers, provider)
		}
	}
	sort.Strings(providers)
	type alias struct {
		name  string
		price model.LLMPrice
	}
	var aliases []alias
	canonical := make(map[string]model.LLMPrice)
	for _, provider := range providers {
		prefixes := developerFamilies[provider]
		providerData := raw[provider]
		modelKeys := make([]string, 0, len(providerData.Models))
		for key := range providerData.Models {
			modelKeys = append(modelKeys, key)
		}
		sort.Strings(modelKeys)
		for _, modelKey := range modelKeys {
			entry := providerData.Models[modelKey]
			modelID := strings.ToLower(strings.TrimSpace(entry.ID))
			family := strings.ToLower(strings.TrimSpace(entry.Family))
			if modelID == "" || !hasAnyPrefix(family, prefixes) {
				continue
			}
			if strings.Contains(modelID, "embed") || strings.Contains(family, "embed") {
				continue
			}
			if !containsStringFold(entry.Modalities.Output, "text") {
				continue
			}
			price := model.LLMPrice{
				Input:      entry.Cost.Input,
				Output:     entry.Cost.Output,
				CacheRead:  entry.Cost.CacheRead,
				CacheWrite: entry.Cost.CacheWrite,
			}
			if !validPrice(price) {
				continue
			}
			key := normalizePriceKey(modelID)
			if key == "" {
				continue
			}
			if _, exists := canonical[key]; !exists {
				canonical[key] = price
			}
			if strings.TrimSpace(entry.Name) != "" {
				aliases = append(aliases, alias{name: entry.Name, price: price})
			}
		}
	}
	result := make(map[string]model.LLMPrice, len(canonical))
	for key, price := range canonical {
		result[key] = price
	}
	// Canonical IDs win over aliases; aliases never overwrite an existing key.
	for key, price := range canonical {
		insertAliasCandidates(result, key, price)
	}
	for _, item := range aliases {
		insertDisplayAliases(result, item.name, item.price)
	}
	return result, nil
}

func parseOpenRouter(body []byte) (map[string]model.LLMPrice, error) {
	var raw struct {
		Data []struct {
			ID      string                     `json:"id"`
			Name    string                     `json:"name"`
			Pricing map[string]json.RawMessage `json:"pricing"`
			Arch    struct {
				OutputModalities []string `json:"output_modalities"`
				Modality         string   `json:"modality"`
			} `json:"architecture"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, fmt.Errorf("parse openrouter: %w", err)
	}
	type entry struct {
		key   string
		name  string
		price model.LLMPrice
	}
	var entries []entry
	for _, item := range raw.Data {
		id := strings.TrimSpace(item.ID)
		if id == "" || strings.HasPrefix(id, "~") || strings.Contains(id, ":") {
			continue
		}
		if len(item.Arch.OutputModalities) > 0 && !containsStringFold(item.Arch.OutputModalities, "text") {
			continue
		}
		if len(item.Arch.OutputModalities) == 0 && item.Arch.Modality != "" && !strings.Contains(strings.ToLower(item.Arch.Modality), "text") {
			continue
		}
		if _, ok := item.Pricing["prompt"]; !ok {
			if _, ok := item.Pricing["completion"]; !ok {
				continue
			}
		}
		parseField := func(key string) (float64, bool) {
			raw, ok := item.Pricing[key]
			if !ok || len(raw) == 0 || string(raw) == "null" {
				return 0, true
			}
			return parsePriceNumber(raw)
		}
		prompt, ok := parseField("prompt")
		if !ok {
			continue
		}
		completion, ok := parseField("completion")
		if !ok {
			continue
		}
		cacheRead, ok := parseField("input_cache_read")
		if !ok {
			continue
		}
		cacheWrite, ok := parseField("input_cache_write")
		if !ok {
			continue
		}
		price := model.LLMPrice{
			Input:      prompt * 1_000_000,
			Output:     completion * 1_000_000,
			CacheRead:  cacheRead * 1_000_000,
			CacheWrite: cacheWrite * 1_000_000,
		}
		if !validPrice(price) {
			continue
		}
		key := normalizePriceKey(id)
		if key == "" {
			continue
		}
		entries = append(entries, entry{key: key, name: item.Name, price: price})
	}
	result := make(map[string]model.LLMPrice, len(entries))
	for _, item := range entries {
		if _, exists := result[item.key]; !exists {
			result[item.key] = item.price
		}
	}
	for _, item := range entries {
		insertAliasCandidates(result, item.key, item.price)
	}
	for _, item := range entries {
		insertDisplayAliases(result, item.name, item.price)
	}
	return result, nil
}

func parsePriceNumber(raw json.RawMessage) (float64, bool) {
	if len(raw) == 0 {
		return 0, false
	}
	var number float64
	if err := json.Unmarshal(raw, &number); err == nil {
		if math.IsNaN(number) || math.IsInf(number, 0) || number < 0 {
			return 0, false
		}
		return number, true
	}
	var text string
	if err := json.Unmarshal(raw, &text); err != nil {
		return 0, false
	}
	number, err := strconv.ParseFloat(strings.TrimSpace(text), 64)
	if err != nil || math.IsNaN(number) || math.IsInf(number, 0) || number < 0 {
		return 0, false
	}
	return number, true
}

func parseLiteLLM(body []byte) (map[string]model.LLMPrice, error) {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, fmt.Errorf("parse litellm: %w", err)
	}
	keys := make([]string, 0, len(raw))
	for key := range raw {
		if key == "sample_spec" {
			continue
		}
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool {
		leftPrefixed := strings.Contains(keys[i], "/")
		rightPrefixed := strings.Contains(keys[j], "/")
		if leftPrefixed != rightPrefixed {
			return !leftPrefixed
		}
		return keys[i] < keys[j]
	})
	type entry struct {
		key   string
		price model.LLMPrice
	}
	var entries []entry
	for _, rawKey := range keys {
		var item struct {
			Input      *float64 `json:"input_cost_per_token"`
			Output     *float64 `json:"output_cost_per_token"`
			CacheRead  *float64 `json:"cache_read_input_token_cost"`
			CacheWrite *float64 `json:"cache_creation_input_token_cost"`
			Mode       string   `json:"mode"`
		}
		if err := json.Unmarshal(raw[rawKey], &item); err != nil {
			continue
		}
		mode := strings.ToLower(strings.TrimSpace(item.Mode))
		if mode != "" && mode != "chat" && mode != "responses" && mode != "completion" && mode != "text" {
			continue
		}
		if item.Input == nil && item.Output == nil {
			continue
		}
		price := model.LLMPrice{}
		if item.Input != nil {
			price.Input = *item.Input * 1_000_000
		}
		if item.Output != nil {
			price.Output = *item.Output * 1_000_000
		}
		if item.CacheRead != nil {
			price.CacheRead = *item.CacheRead * 1_000_000
		}
		if item.CacheWrite != nil {
			price.CacheWrite = *item.CacheWrite * 1_000_000
		}
		if !validPrice(price) {
			continue
		}
		key := normalizePriceKey(rawKey)
		if key == "" {
			continue
		}
		entries = append(entries, entry{key: key, price: price})
	}
	result := make(map[string]model.LLMPrice, len(entries))
	for _, item := range entries {
		if _, exists := result[item.key]; !exists {
			result[item.key] = item.price
		}
	}
	for _, item := range entries {
		insertAliasCandidates(result, item.key, item.price)
	}
	return result, nil
}

func hasAnyPrefix(value string, prefixes []string) bool {
	for _, prefix := range prefixes {
		if strings.HasPrefix(value, prefix) {
			return true
		}
	}
	return false
}

func containsStringFold(values []string, target string) bool {
	for _, value := range values {
		if strings.EqualFold(strings.TrimSpace(value), target) {
			return true
		}
	}
	return false
}

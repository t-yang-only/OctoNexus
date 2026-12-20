package sitesync

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/bestruirui/octopus/internal/model"
)

const siteModelFetchUserAgent = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/132.0.0.0 Safari/537.36"

// 形如 "/v1" 的 API 版本路径段; 前导 [^/] 避免把 "//v1.example.com" 主机误判为版本段。
var siteModelAPIVersionSegment = regexp.MustCompile(`(?i)[^/]/v\d`)

// siteModelFetcher 从单个模型列表端点拉取模型名称。
type siteModelFetcher func(client *http.Client, ctx context.Context, siteRecord *model.Site, endpoint string, token string) ([]string, error)

// fetchSiteUpstreamModels 按站点默认协议探测上游模型列表, 替代 Hureru 的 helper.FetchModels。
func fetchSiteUpstreamModels(ctx context.Context, siteRecord *model.Site, account *model.SiteAccount, tokenValue string) ([]string, error) {
	if siteRecord == nil {
		return nil, fmt.Errorf("site is nil")
	}
	client, err := siteHTTPClient(ctx, siteRecord, account)
	if err != nil {
		return nil, err
	}

	fetchers := []siteModelFetcher{fetchSiteOpenAIModels}
	switch siteRecord.PlatformDefaultRouteType() {
	case model.SiteModelRouteTypeAnthropic:
		fetchers = []siteModelFetcher{fetchSiteAnthropicModels, fetchSiteOpenAIModels}
	case model.SiteModelRouteTypeGemini:
		fetchers = []siteModelFetcher{fetchSiteGeminiModels, fetchSiteOpenAIModels}
	}

	endpoints := siteModelFetchEndpoints(siteRecord)
	var firstErr error
	for _, fetch := range fetchers {
		for i, endpoint := range endpoints {
			fetched, fetchErr := fetch(client, ctx, siteRecord, endpoint, tokenValue)
			if len(fetched) > 0 {
				return fetched, nil
			}
			if fetchErr != nil {
				if errors.As(fetchErr, new(*url.Error)) {
					if firstErr != nil {
						return nil, firstErr
					}
					return nil, fetchErr
				}
				if i == 0 && firstErr == nil {
					firstErr = fetchErr
				}
			}
		}
	}
	return []string{}, firstErr
}

func siteModelFetchEndpoints(siteRecord *model.Site) []string {
	if siteRecord == nil {
		return nil
	}
	bases := make([]string, 0, 1+len(siteRecord.RouteBaseURLs))
	seenBase := make(map[string]struct{})
	appendBase := func(raw string) {
		trimmed := strings.TrimRight(strings.TrimSpace(raw), "/")
		if trimmed == "" {
			return
		}
		key := strings.ToLower(trimmed)
		if _, ok := seenBase[key]; ok {
			return
		}
		seenBase[key] = struct{}{}
		bases = append(bases, trimmed)
	}
	appendBase(siteRecord.BaseURL)
	for _, item := range siteRecord.RouteBaseURLs {
		appendBase(item.BaseURL)
	}

	endpoints := make([]string, 0, len(bases)*4)
	seenEndpoint := make(map[string]struct{})
	appendEndpoint := func(endpoint string) {
		key := strings.ToLower(endpoint)
		if _, ok := seenEndpoint[key]; ok {
			return
		}
		seenEndpoint[key] = struct{}{}
		endpoints = append(endpoints, endpoint)
	}
	for _, baseURL := range bases {
		appendEndpoint(baseURL + "/models")
		if !siteModelAPIVersionSegment.MatchString(baseURL) {
			appendEndpoint(baseURL + "/v1/models")
			appendEndpoint(baseURL + "/api/v1/models")
			appendEndpoint(baseURL + "/v1beta/models")
		}
	}
	return endpoints
}

func applyDefaultSiteModelRequestHeaders(req *http.Request, siteRecord *model.Site) {
	if req == nil {
		return
	}
	if req.Header.Get("User-Agent") == "" {
		req.Header.Set("User-Agent", siteModelFetchUserAgent)
	}
	if req.Header.Get("Accept") == "" {
		req.Header.Set("Accept", "application/json, text/plain, */*")
	}
	if req.Header.Get("Accept-Language") == "" {
		req.Header.Set("Accept-Language", "zh-CN,zh;q=0.9,en;q=0.8")
	}
	if siteRecord == nil {
		return
	}
	for _, header := range siteRecord.CustomHeader {
		if value, ok := resolveSiteCustomHeaderValue(header); ok && strings.TrimSpace(header.HeaderKey) != "" {
			req.Header.Set(strings.TrimSpace(header.HeaderKey), value)
		}
	}
}

func fetchSiteOpenAIModels(client *http.Client, ctx context.Context, siteRecord *model.Site, endpoint string, token string) ([]string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	applyDefaultSiteModelRequestHeaders(req, siteRecord)
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	result, err := decodeSiteModelList[model.OpenAIModelList](resp)
	if err != nil {
		return nil, err
	}
	models := make([]string, 0, len(result.Data))
	for _, item := range result.Data {
		models = append(models, item.ID)
	}
	return models, nil
}

func fetchSiteAnthropicModels(client *http.Client, ctx context.Context, siteRecord *model.Site, endpoint string, token string) ([]string, error) {
	var allModels []string
	var afterID string
	for {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
		if err != nil {
			return nil, err
		}
		applyDefaultSiteModelRequestHeaders(req, siteRecord)
		req.Header.Set("X-Api-Key", token)
		req.Header.Set("Anthropic-Version", "2023-06-01")
		if afterID != "" {
			q := req.URL.Query()
			q.Set("after_id", afterID)
			req.URL.RawQuery = q.Encode()
		}
		resp, err := client.Do(req)
		if err != nil {
			return nil, err
		}
		result, err := decodeSiteModelList[model.AnthropicModelList](resp)
		if err != nil {
			return nil, err
		}
		for _, item := range result.Data {
			allModels = append(allModels, item.ID)
		}
		if !result.HasMore || result.LastID == "" || result.LastID == afterID {
			break
		}
		afterID = result.LastID
	}
	return allModels, nil
}

type siteGeminiModelList struct {
	Models []struct {
		Name string `json:"name"`
	} `json:"models"`
	NextPageToken string `json:"nextPageToken"`
}

func fetchSiteGeminiModels(client *http.Client, ctx context.Context, siteRecord *model.Site, endpoint string, token string) ([]string, error) {
	var allModels []string
	pageToken := ""
	for {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
		if err != nil {
			return nil, err
		}
		applyDefaultSiteModelRequestHeaders(req, siteRecord)
		req.Header.Set("X-Goog-Api-Key", token)
		if pageToken != "" {
			q := req.URL.Query()
			q.Set("pageToken", pageToken)
			req.URL.RawQuery = q.Encode()
		}
		resp, err := client.Do(req)
		if err != nil {
			return nil, err
		}
		result, err := decodeSiteModelList[siteGeminiModelList](resp)
		if err != nil {
			return nil, err
		}
		for _, item := range result.Models {
			allModels = append(allModels, strings.TrimPrefix(item.Name, "models/"))
		}
		if result.NextPageToken == "" || result.NextPageToken == pageToken {
			break
		}
		pageToken = result.NextPageToken
	}
	return allModels, nil
}

func decodeSiteModelList[T any](resp *http.Response) (T, error) {
	defer resp.Body.Close()
	var result T
	bodyBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		return result, err
	}
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		if payload, ok := parseSiteJSONMap(bodyBytes); ok {
			if message := extractSiteResponseMessage(payload); message != "" {
				return result, fmt.Errorf("http %d: %s", resp.StatusCode, message)
			}
		}
		if summary := extractSiteHTMLResponseSummary(resp.Header.Get("Content-Type"), bodyBytes); summary != "" {
			return result, fmt.Errorf("http %d: %s", resp.StatusCode, summary)
		}
		return result, fmt.Errorf("http %d: %s", resp.StatusCode, strings.TrimSpace(string(bodyBytes)))
	}
	if len(bodyBytes) == 0 {
		return result, nil
	}
	if err := json.Unmarshal(bodyBytes, &result); err != nil {
		if summary := extractSiteHTMLResponseSummary(resp.Header.Get("Content-Type"), bodyBytes); summary != "" {
			return result, fmt.Errorf("decode response failed: %s", summary)
		}
		return result, fmt.Errorf("decode response failed: %w", err)
	}
	return result, nil
}

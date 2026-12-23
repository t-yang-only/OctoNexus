package relay

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/bestruirui/octopus/internal/accounttest"
	"github.com/bestruirui/octopus/internal/model"
	"github.com/tidwall/gjson"
)

const (
	capabilityCaseTimeout     = 180 * time.Second
	capabilityCaseConcurrency = 3
	capabilityResponseLimit   = 4 * 1024 * 1024
	capabilityStoredReplyCap  = 64 * 1024
	capabilityMaxPromptLength = 100000
)

type capabilityCaseSpec struct {
	entry  accounttest.CapabilityCatalogCase
	prompt string
	custom bool
	graded bool
}

type capabilityReply struct {
	Reply string
	Model string
	ID    string
	Usage *accounttest.CapabilityUsage
}

type capabilityTransportError struct {
	StatusCode int
	Message    string
}

func (e *capabilityTransportError) Error() string { return e.Message }

// RunCapabilityBenchmark runs selected Cockpit Tools benchmark cases against one saved channel key.
func RunCapabilityBenchmark(ctx context.Context, request accounttest.CapabilityRunRequest) (accounttest.CapabilityResult, error) {
	started := time.Now().UTC()
	result := accounttest.CapabilityResult{
		ID:           newFingerprintID(),
		BatchID:      strings.TrimSpace(request.BatchID),
		ChannelID:    request.ChannelID,
		KeyName:      strings.TrimSpace(request.KeyName),
		Model:        strings.TrimSpace(request.Model),
		Effort:       normalizeFingerprintEffort(request.Effort),
		StartedAt:    started.Format(time.RFC3339Nano),
		CaseIDs:      []string{},
		CustomPrompt: strings.TrimSpace(request.CustomPrompt),
		Cases:        []accounttest.CapabilityCaseResult{},
	}
	if result.BatchID == "" {
		result.BatchID = newFingerprintID()
	}
	if result.ChannelID <= 0 {
		return result, newProbeError(http.StatusBadRequest, "channel id is required")
	}
	if result.Model == "" {
		return result, newProbeError(http.StatusBadRequest, "model is required")
	}
	if ctx == nil {
		ctx = context.Background()
	}

	// Resolve selected catalog cases in request order, rejecting unknown/duplicate ids.
	catalog, err := accounttest.CapabilityCatalogData()
	if err != nil {
		return result, newProbeError(http.StatusInternalServerError, "capability catalog is unavailable")
	}
	caseIDs := request.CaseIDs
	if len(caseIDs) == 0 {
		caseIDs = catalog.DefaultCaseIDs
	}
	seen := make(map[string]bool, len(caseIDs))
	specs := make([]capabilityCaseSpec, 0, len(caseIDs))
	for _, rawID := range caseIDs {
		id := strings.TrimSpace(rawID)
		if id == "" || seen[id] {
			continue
		}
		entry, ok := accounttest.CapabilityCaseByID(id)
		if !ok {
			return result, newProbeError(http.StatusBadRequest, "unknown capability case %q", id)
		}
		seen[id] = true
		spec := capabilityCaseSpec{
			entry:  entry,
			prompt: entry.Prompt,
			custom: entry.Custom,
			graded: !accounttest.IsManualCapabilityCase(entry),
		}
		if entry.Custom {
			if result.CustomPrompt == "" {
				return result, newProbeError(http.StatusBadRequest, "custom prompt is required for the custom case")
			}
			if utf8.RuneCountInString(result.CustomPrompt) > capabilityMaxPromptLength {
				return result, newProbeError(http.StatusBadRequest, "custom prompt is too long")
			}
			spec.prompt = result.CustomPrompt
		} else if len(entry.Prompt) > capabilityMaxPromptLength {
			return result, newProbeError(http.StatusBadRequest, "capability case prompt is too long")
		}
		specs = append(specs, spec)
		result.CaseIDs = append(result.CaseIDs, id)
	}
	if len(specs) == 0 {
		return result, newProbeError(http.StatusBadRequest, "at least one capability case is required")
	}

	resolved, err := resolveFingerprintTarget(result.ChannelID, result.Model, result.KeyName, model.Protocol(request.Protocol))
	if err != nil {
		return result, err
	}
	result.ChannelName = resolved.channel.Name
	result.KeyName = resolved.key.Name
	channelKey := model.ChannelKey{ChannelID: result.ChannelID, ChannelKeyConfig: resolved.key}
	client, closeIdle, err := resolveUpstreamClient(resolved.channel, &channelKey)
	if err != nil {
		return result, newProbeError(
			http.StatusBadRequest,
			"failed to resolve upstream client: %s",
			sanitizeProbeMessage(err.Error(), resolved.key.Key),
		)
	}
	if closeIdle != nil {
		defer closeIdle()
	}
	overrides, err := fingerprintParamOverride(resolved.channel)
	if err != nil {
		return result, newProbeError(http.StatusBadRequest, "%s", sanitizeProbeMessage(err.Error(), resolved.key.Key))
	}
	protocols := buildProbeProtocolCandidates(resolved.first, resolved.grant.Protocols)

	caseResults := make([]accounttest.CapabilityCaseResult, len(specs))
	usedProtocols := make([]model.Protocol, len(specs))
	jobs := make(chan int)
	var waitGroup sync.WaitGroup
	workers := capabilityCaseConcurrency
	if resolved.key.MaxConcurrency > 0 && resolved.key.MaxConcurrency < workers {
		workers = resolved.key.MaxConcurrency
	}
	if workers < 1 {
		workers = 1
	}
	if workers > len(specs) {
		workers = len(specs)
	}
	for i := 0; i < workers; i++ {
		waitGroup.Add(1)
		go func() {
			defer waitGroup.Done()
			for index := range jobs {
				spec := specs[index]
				caseResult, usedProtocol := runCapabilityCase(
					ctx, client, resolved.channel, resolved.key, resolved.grant, result.Model, result.Effort,
					overrides, protocols, spec,
				)
				caseResults[index] = caseResult
				usedProtocols[index] = usedProtocol
			}
		}()
	}
	for index := range specs {
		select {
		case jobs <- index:
		case <-ctx.Done():
			break
		}
		if ctx.Err() != nil {
			break
		}
	}
	close(jobs)
	waitGroup.Wait()
	for i := range caseResults {
		if caseResults[i].CaseID == "" {
			spec := specs[i]
			caseResults[i] = accounttest.CapabilityCaseResult{
				CaseID:   spec.entry.ID,
				Suite:    spec.entry.Suite,
				LabelKey: spec.entry.LabelKey,
				Graded:   spec.graded,
				Status:   "failed",
				Error:    "测试已取消",
			}
		}
		if caseResults[i].LabelKey == "" {
			caseResults[i].LabelKey = specs[i].entry.LabelKey
		}
		if caseResults[i].Graded != specs[i].graded {
			caseResults[i].Graded = specs[i].graded
		}
	}

	finished := time.Now().UTC()
	result.FinishedAt = finished.Format(time.RFC3339Nano)
	result.DurationMS = finished.Sub(started).Milliseconds()
	protocolUsed := model.Protocol(0)
	for _, used := range usedProtocols {
		if used != 0 {
			protocolUsed = used
			break
		}
	}
	result.Protocol = uint8(protocolUsed)
	if result.Protocol == 0 && len(protocols) > 0 {
		result.Protocol = uint8(protocols[0])
	}
	result.Cases = caseResults
	result.Aggregate = aggregateCapabilityResults(caseResults)

	if ctx.Err() != nil {
		result.Status = "cancelled"
		result.Error = "测试已取消"
	} else if result.Aggregate.CompletedCases == 0 {
		result.Status = "failed"
		result.Error = "所有题目均未完成"
		for _, item := range caseResults {
			if item.Error != "" {
				result.Error = item.Error
				break
			}
		}
	} else {
		result.Status = "completed"
	}
	return result, nil
}

func runCapabilityCase(
	ctx context.Context,
	client *http.Client,
	channel model.Channel,
	key model.ChannelKeyConfig,
	grant model.ChannelGrantConfig,
	modelName string,
	effort string,
	overrides map[string]any,
	protocols []model.Protocol,
	spec capabilityCaseSpec,
) (accounttest.CapabilityCaseResult, model.Protocol) {
	started := time.Now()
	result := accounttest.CapabilityCaseResult{
		CaseID:   spec.entry.ID,
		Suite:    spec.entry.Suite,
		LabelKey: spec.entry.LabelKey,
		Graded:   spec.graded,
		Status:   "failed",
	}
	if spec.custom {
		result.Prompt = spec.prompt
	}
	var lastErr error
	var usedProtocol model.Protocol
	for idx, protocol := range protocols {
		if ctx.Err() != nil {
			lastErr = ctx.Err()
			break
		}
		if protocol == model.ProtocolOpenAIImage {
			continue
		}
		reply, err := requestCapabilityReply(ctx, client, channel, key, protocol, modelName, effort, overrides, spec.prompt)
		if err == nil {
			result.Status = "completed"
			result.Reply = truncateUTF8(reply.Reply, capabilityStoredReplyCap)
			result.ResponseModel = reply.Model
			result.ResponseID = reply.ID
			result.Usage = reply.Usage
			usedProtocol = protocol
			if spec.graded {
				result.Score = accounttest.GradeCapabilityReply(spec.entry, reply.Reply)
			}
			result.DurationMS = time.Since(started).Milliseconds()
			return result, usedProtocol
		}
		lastErr = err
		if idx+1 < len(protocols) && capabilityShouldFallback(err, protocol, protocols[idx+1], grant.Protocols) {
			continue
		}
		break
	}
	result.DurationMS = time.Since(started).Milliseconds()
	if ctx.Err() != nil {
		result.Error = "测试已取消"
	} else if lastErr != nil {
		result.Error = sanitizeProbeMessage(lastErr.Error(), key.Key)
	} else {
		result.Error = "no supported chat protocol"
	}
	return result, usedProtocol
}

func capabilityShouldFallback(err error, current, next model.Protocol, declared model.Protocol) bool {
	if err == nil {
		return false
	}
	var transportErr *capabilityTransportError
	if errors.As(err, &transportErr) {
		if transportErr.StatusCode != 0 {
			if isProtocolIncompatibilityStatus(transportErr.StatusCode, transportErr.Message) {
				return true
			}
			if transportErr.StatusCode == http.StatusUnauthorized || transportErr.StatusCode == http.StatusForbidden {
				currentAnthropic := current == model.ProtocolAnthropicMessage
				nextAnthropic := next == model.ProtocolAnthropicMessage
				if currentAnthropic && !nextAnthropic {
					return true
				}
				if !currentAnthropic && nextAnthropic && declared&model.ProtocolAnthropicMessage != 0 {
					return true
				}
			}
			return false
		}
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	return messageIndicatesProtocolIncompatibility(err.Error())
}

func capabilityRequestBody(protocol model.Protocol, modelName, prompt, effort, deliveryInstructions string) map[string]any {
	var body map[string]any
	switch protocol {
	case model.ProtocolOpenAIChatCompletion:
		messages := []map[string]any{}
		if strings.TrimSpace(deliveryInstructions) != "" {
			messages = append(messages, map[string]any{"role": "system", "content": deliveryInstructions})
		}
		messages = append(messages, map[string]any{"role": "user", "content": prompt})
		body = map[string]any{"model": modelName, "messages": messages, "stream": false}
		if effort != "" {
			body["reasoning_effort"] = effort
		}
	case model.ProtocolOpenAIResponse:
		body = map[string]any{
			"model":        modelName,
			"input":        []map[string]any{{"type": "message", "role": "user", "content": []map[string]any{{"type": "input_text", "text": prompt}}}},
			"instructions": deliveryInstructions,
			"store":        false,
			"stream":       false,
		}
		if effort != "" {
			body["reasoning"] = map[string]any{"effort": effort}
		}
	case model.ProtocolAnthropicMessage:
		body = map[string]any{
			"model":      modelName,
			"system":     deliveryInstructions,
			"messages":   []map[string]any{{"role": "user", "content": prompt}},
			"max_tokens": 8192,
			"stream":     false,
		}
		if effort != "" {
			if effort == "none" {
				body["thinking"] = map[string]any{"type": "disabled"}
			} else {
				body["thinking"] = map[string]any{"type": "adaptive"}
				body["output_config"] = map[string]any{"effort": effort}
			}
		}
	}
	return body
}

func capabilityRequestHeaders(channel model.Channel, key string, protocol model.Protocol) http.Header {
	headers := make(http.Header)
	headers.Set("Content-Type", "application/json")
	headers.Set("Accept", "application/json")
	if protocol == model.ProtocolAnthropicMessage {
		headers.Set("x-api-key", key)
		headers.Set("anthropic-version", "2023-06-01")
	} else {
		headers.Set("Authorization", "Bearer "+key)
	}
	for _, header := range channel.CustomHeader {
		name := strings.TrimSpace(header.HeaderKey)
		if name == "" {
			continue
		}
		lower := strings.ToLower(name)
		if lower == "content-type" || lower == "accept" {
			continue
		}
		if isCapabilitySensitiveHeader(lower) && headers.Get(name) != "" {
			continue
		}
		value := clientHeaderPlaceholder.ReplaceAllString(header.HeaderValue, "")
		headers.Set(name, value)
	}
	return headers
}

func isCapabilitySensitiveHeader(lower string) bool {
	switch lower {
	case "authorization", "x-api-key", "api-key", "x-goog-api-key", "cookie", "proxy-authorization":
		return true
	default:
		return false
	}
}

func requestCapabilityReply(
	ctx context.Context,
	client *http.Client,
	channel model.Channel,
	key model.ChannelKeyConfig,
	protocol model.Protocol,
	modelName string,
	effort string,
	overrides map[string]any,
	prompt string,
) (capabilityReply, error) {
	body := capabilityRequestBody(protocol, modelName, prompt, effort, capabilityDeliveryInstructions())
	for name, value := range overrides {
		body[name] = value
	}
	payload, err := json.Marshal(body)
	if err != nil {
		return capabilityReply{}, fmt.Errorf("encode request: %w", err)
	}
	url := fingerprintEndpoint(channel, protocol)
	reqCtx, cancel := context.WithTimeout(ctx, capabilityCaseTimeout)
	defer cancel()
	request, err := http.NewRequestWithContext(reqCtx, http.MethodPost, url, bytes.NewReader(payload))
	if err != nil {
		return capabilityReply{}, fmt.Errorf("build request: %w", err)
	}
	for name, values := range capabilityRequestHeaders(channel, key.Key, protocol) {
		for _, value := range values {
			request.Header.Add(name, value)
		}
	}
	resp, err := client.Do(request)
	if err != nil {
		if ctx.Err() != nil {
			return capabilityReply{}, ctx.Err()
		}
		if reqCtx.Err() != nil {
			return capabilityReply{}, errors.New("upstream request timed out")
		}
		return capabilityReply{}, fmt.Errorf("request failed: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, capabilityResponseLimit+1))
	if err != nil {
		return capabilityReply{}, fmt.Errorf("read upstream response: %w", err)
	}
	if len(raw) > capabilityResponseLimit {
		return capabilityReply{}, errors.New("upstream response is too large")
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		message := extractCapabilityErrorMessage(raw)
		if message == "" {
			message = strings.TrimSpace(resp.Status)
		}
		message = sanitizeProbeMessage(message, key.Key)
		return capabilityReply{}, &capabilityTransportError{
			StatusCode: resp.StatusCode,
			Message:    fmt.Sprintf("HTTP %d: %s", resp.StatusCode, message),
		}
	}
	contentType := strings.ToLower(resp.Header.Get("Content-Type"))
	if strings.Contains(contentType, "text/event-stream") {
		return capabilityReply{}, errors.New("upstream returned SSE for a non-streaming request")
	}
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		return capabilityReply{}, errors.New("upstream returned invalid JSON")
	}
	if errMsg := extractCapabilitySuccessError(raw); errMsg != "" {
		return capabilityReply{}, &capabilityTransportError{StatusCode: 0, Message: sanitizeProbeMessage(errMsg, key.Key)}
	}
	reply := extractCapabilityReplyFromJSON(raw, protocol)
	if reply.Reply == "" && reply.Model == "" && reply.ID == "" && reply.Usage == nil {
		// Some providers wrap the actual payload under "data".
		if nested := gjson.GetBytes(raw, "data"); nested.Exists() && nested.Type == gjson.JSON {
			reply = extractCapabilityReplyFromJSON([]byte(nested.Raw), protocol)
		}
	}
	return reply, nil
}

func capabilityDeliveryInstructions() string {
	catalog, err := accounttest.CapabilityCatalogData()
	if err != nil {
		return ""
	}
	return catalog.DeliveryInstructions
}

func extractCapabilityErrorMessage(raw []byte) string {
	for _, path := range []string{"error.message", "error", "message", "detail"} {
		value := gjson.GetBytes(raw, path)
		if !value.Exists() || value.Type == gjson.Null {
			continue
		}
		if value.Type == gjson.String {
			if strings.TrimSpace(value.String()) != "" {
				return value.String()
			}
			continue
		}
		if value.Type == gjson.JSON {
			if nested := value.Get("message"); nested.Exists() && nested.Type == gjson.String && strings.TrimSpace(nested.String()) != "" {
				return nested.String()
			}
		}
	}
	return ""
}

func extractCapabilitySuccessError(raw []byte) string {
	value := gjson.GetBytes(raw, "error")
	if !value.Exists() || value.Type == gjson.Null {
		return ""
	}
	if value.Type == gjson.String {
		return strings.TrimSpace(value.String())
	}
	if value.Type == gjson.JSON {
		if message := value.Get("message"); message.Type == gjson.String {
			return strings.TrimSpace(message.String())
		}
	}
	return ""
}

func extractCapabilityReplyFromJSON(raw []byte, protocol model.Protocol) capabilityReply {
	reply := capabilityReply{
		Model: firstJSONString(raw, "model", "response_model"),
		ID:    firstJSONString(raw, "id", "response_id"),
	}
	switch protocol {
	case model.ProtocolOpenAIChatCompletion:
		content := gjson.GetBytes(raw, "choices.0.message.content")
		if content.Type == gjson.String {
			reply.Reply = content.String()
		} else if content.IsArray() {
			var builder strings.Builder
			for _, part := range content.Array() {
				if text := part.Get("text"); text.Type == gjson.String {
					builder.WriteString(text.String())
				}
			}
			reply.Reply = builder.String()
		}
		if reply.Reply == "" {
			if refusal := gjson.GetBytes(raw, "choices.0.message.refusal"); refusal.Type == gjson.String {
				reply.Reply = refusal.String()
			}
		}
	case model.ProtocolOpenAIResponse:
		var builder strings.Builder
		for _, item := range gjson.GetBytes(raw, "output").Array() {
			if item.Get("type").String() != "message" {
				continue
			}
			for _, part := range item.Get("content").Array() {
				if part.Get("type").String() == "output_text" {
					builder.WriteString(part.Get("text").String())
				}
			}
		}
		if builder.Len() == 0 {
			if text := gjson.GetBytes(raw, "output_text"); text.Type == gjson.String {
				builder.WriteString(text.String())
			}
		}
		reply.Reply = builder.String()
	case model.ProtocolAnthropicMessage:
		var builder strings.Builder
		for _, block := range gjson.GetBytes(raw, "content").Array() {
			if block.Get("type").String() == "text" {
				builder.WriteString(block.Get("text").String())
			}
		}
		reply.Reply = builder.String()
	}
	usage := gjson.GetBytes(raw, "usage")
	if usage.Exists() && usage.Type == gjson.JSON {
		input := usage.Get("prompt_tokens").Int()
		if input == 0 {
			input = usage.Get("input_tokens").Int()
		}
		output := usage.Get("completion_tokens").Int()
		if output == 0 {
			output = usage.Get("output_tokens").Int()
		}
		total := usage.Get("total_tokens").Int()
		if total == 0 {
			total = input + output
		}
		if input != 0 || output != 0 || total != 0 {
			reply.Usage = &accounttest.CapabilityUsage{InputTokens: input, OutputTokens: output, TotalTokens: total}
		}
	}
	return reply
}

func firstJSONString(raw []byte, paths ...string) string {
	for _, path := range paths {
		value := gjson.GetBytes(raw, path)
		if value.Type == gjson.String && strings.TrimSpace(value.String()) != "" {
			return value.String()
		}
	}
	return ""
}

func aggregateCapabilityResults(cases []accounttest.CapabilityCaseResult) accounttest.CapabilityAggregate {
	aggregate := accounttest.CapabilityAggregate{
		TotalCases: len(cases),
		Categories: []accounttest.CapabilityCategory{},
	}
	categories := map[string]*accounttest.CapabilityCategory{}
	categoryOrder := []string{"IFEval", "SimpleBench", "LiveBench", "Cockpit", "Manual"}
	for _, suite := range categoryOrder {
		categories[suite] = &accounttest.CapabilityCategory{Suite: suite}
	}
	for _, item := range cases {
		entry, ok := accounttest.CapabilityCaseByID(item.CaseID)
		suite := item.Suite
		manual := !item.Graded
		if ok {
			suite = entry.Suite
			manual = accounttest.IsManualCapabilityCase(entry)
		}
		if suite == "" {
			suite = "Unknown"
		}
		category := categories[suite]
		if category == nil {
			category = &accounttest.CapabilityCategory{Suite: suite}
			categories[suite] = category
			categoryOrder = append(categoryOrder, suite)
		}
		category.TotalCases++
		if manual {
			category.ManualCases++
			aggregate.ManualCases++
		}
		if item.Status == "completed" {
			aggregate.CompletedCases++
			category.CompletedCases++
		} else {
			aggregate.FailedCases++
			category.FailedCases++
		}
		if !manual && item.Status == "completed" && item.Score != nil {
			score := item.Score
			aggregate.GradedCases++
			category.GradedCases++
			category.PassedChecks += score.Passed
			category.TotalChecks += score.Total
			aggregate.PassedChecks += score.Passed
			aggregate.TotalChecks += score.Total
			for _, check := range score.Checks {
				if check.Dimension == "format" {
					category.FormatTotal++
					aggregate.FormatTotal++
					if check.Passed {
						category.FormatPassed++
						aggregate.FormatPassed++
					}
				} else {
					category.AnswerTotal++
					aggregate.AnswerTotal++
					if check.Passed {
						category.AnswerPassed++
						aggregate.AnswerPassed++
					}
				}
			}
			switch score.Status {
			case "passed":
				aggregate.PassedCases++
				category.PassedCases++
			case "partial":
				aggregate.PartialCases++
				category.PartialCases++
			case "invalid":
				aggregate.InvalidCases++
				category.InvalidCases++
			case "tooLong":
				aggregate.TooLongCases++
				category.TooLongCases++
			default:
				aggregate.FailedScore++
				category.FailedScore++
			}
		}
	}
	for _, suite := range categoryOrder {
		category := categories[suite]
		if category == nil || category.TotalCases == 0 {
			continue
		}
		if category.TotalChecks > 0 {
			score := float64(category.PassedChecks) / float64(category.TotalChecks)
			category.Score = &score
			category.Verdict = capabilityVerdict(score)
		} else if category.ManualCases > 0 && category.CompletedCases > 0 {
			category.Verdict = "manual_only"
		} else {
			category.Verdict = "unavailable"
		}
		aggregate.Categories = append(aggregate.Categories, *category)
	}
	if aggregate.TotalChecks > 0 {
		score := float64(aggregate.PassedChecks) / float64(aggregate.TotalChecks)
		aggregate.Score = &score
		aggregate.Verdict = capabilityVerdict(score)
	} else if aggregate.ManualCases > 0 && aggregate.CompletedCases > 0 {
		aggregate.Verdict = "manual_only"
	} else {
		aggregate.Verdict = "unavailable"
	}
	return aggregate
}

func capabilityVerdict(score float64) string {
	switch {
	case score >= 0.85:
		return "excellent"
	case score >= 0.65:
		return "good"
	case score >= 0.40:
		return "average"
	case score >= 0.20:
		return "weak"
	default:
		return "poor"
	}
}

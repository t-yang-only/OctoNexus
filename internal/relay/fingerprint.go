package relay

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/bestruirui/octopus/internal/accounttest"
	"github.com/bestruirui/octopus/internal/accounttest/dubias"
	"github.com/bestruirui/octopus/internal/model"
	"github.com/bestruirui/octopus/internal/op"
)

const fingerprintSampleRawLimit = 8 * 1024

type fingerprintResolved struct {
	channel model.Channel
	key     model.ChannelKeyConfig
	grant   model.ChannelGrantConfig
	first   model.Protocol
}

// RunChannelFingerprint runs one Dubias three-round fingerprint test against a saved channel key.
func RunChannelFingerprint(ctx context.Context, request accounttest.FingerprintRunRequest) (accounttest.FingerprintResult, error) {
	started := time.Now().UTC()
	result := accounttest.FingerprintResult{
		ID:             newFingerprintID(),
		BatchID:        strings.TrimSpace(request.BatchID),
		ChannelID:      request.ChannelID,
		KeyName:        strings.TrimSpace(request.KeyName),
		Model:          strings.TrimSpace(request.Model),
		Effort:         normalizeFingerprintEffort(request.Effort),
		StartedAt:      started.Format(time.RFC3339Nano),
		Candidates:     []accounttest.FingerprintCandidate{},
		ResponseModels: []string{},
		Samples:        []accounttest.FingerprintSample{},
		Warnings:       []string{},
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

	resolved, err := resolveFingerprintTarget(result.ChannelID, result.Model, result.KeyName, model.Protocol(request.Protocol))
	if err != nil {
		return result, err
	}
	result.ChannelName = resolved.channel.Name
	result.KeyName = resolved.key.Name

	detector, status, err := accounttest.Fingerprints.Ensure(ctx)
	if err != nil {
		return result, newProbeError(
			http.StatusServiceUnavailable,
			"Dubias reference data unavailable: %s",
			sanitizeProbeMessage(err.Error(), resolved.key.Key),
		)
	}
	result.DetectorBuiltAt = status.BuiltAt
	result.DetectorModelCount = status.ModelCount

	channelKey := model.ChannelKey{ChannelID: result.ChannelID, ChannelKeyConfig: resolved.key}
	httpClient, closeIdle, err := resolveUpstreamClient(resolved.channel, &channelKey)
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
	extraHeaders := fingerprintHeaders(resolved.channel)
	paramOverride, err := fingerprintParamOverride(resolved.channel)
	if err != nil {
		return result, newProbeError(http.StatusBadRequest, "%s", sanitizeProbeMessage(err.Error(), resolved.key.Key))
	}

	protocols := buildProbeProtocolCandidates(resolved.first, resolved.grant.Protocols)
	var lastResult *dubias.DetectResult
	var lastProtocol model.Protocol
	for index, protocol := range protocols {
		if ctx.Err() != nil {
			break
		}
		endpoint := fingerprintEndpoint(resolved.channel, protocol)
		api, ok := fingerprintAPI(protocol)
		if !ok {
			continue
		}
		config := dubias.DetectConfig{
			BaseURL:       endpoint,
			Endpoint:      endpoint,
			APIKey:        resolved.key.Key,
			Model:         result.Model,
			API:           api,
			Effort:        result.Effort,
			Count:         3,
			Parallel:      3,
			Timeout:       120 * time.Second,
			HTTPClient:    httpClient,
			ExtraHeaders:  extraHeaders,
			ParamOverride: paramOverride,
		}
		attempt, detectErr := detector.Detect(ctx, config)
		if detectErr != nil {
			return result, newProbeError(
				http.StatusBadRequest,
				"failed to build fingerprint request: %s",
				sanitizeProbeMessage(detectErr.Error(), resolved.key.Key),
			)
		}
		lastResult = attempt
		lastProtocol = protocol
		if attempt.Analysis != nil {
			recordProtocolWorking(result.ChannelID, result.Model, protocol)
			break
		}
		if ctx.Err() != nil {
			break
		}
		if index+1 < len(protocols) && fingerprintShouldFallback(attempt, protocol, protocols[index+1], resolved.grant.Protocols) {
			recordProtocolIncompatible(result.ChannelID, result.Model, protocol)
			continue
		}
		break
	}

	result.Protocol = uint8(lastProtocol)
	finished := time.Now().UTC()
	result.FinishedAt = finished.Format(time.RFC3339Nano)
	result.DurationMS = finished.Sub(started).Milliseconds()

	if ctx.Err() != nil {
		result.Status = "cancelled"
		result.Error = "测试已取消"
		if lastResult != nil {
			fillFingerprintSamples(&result, lastResult)
		}
		return result, nil
	}
	if lastResult == nil {
		result.Status = "failed"
		result.Error = "no supported chat protocol"
		return result, nil
	}
	fillFingerprintResult(&result, lastResult, detector)
	return result, nil
}

func resolveFingerprintTarget(channelID int, modelName, keyName string, requested model.Protocol) (fingerprintResolved, error) {
	var out fingerprintResolved
	channel, err := op.ChannelGet(channelID)
	if err != nil {
		return out, newProbeError(http.StatusNotFound, "channel not found")
	}
	detail, err := op.ChannelDetailGet(channelID)
	if err != nil {
		return out, newProbeError(http.StatusNotFound, "channel not found")
	}
	if !containsString(detail.Models, modelName) {
		return out, newProbeError(http.StatusNotFound, "channel model %q not found", modelName)
	}
	keysByName := make(map[string]model.ChannelKeyConfig, len(detail.Keys))
	for _, key := range detail.Keys {
		keysByName[key.Name] = key
	}
	if keyName != "" {
		key, ok := keysByName[keyName]
		if !ok {
			return out, newProbeError(http.StatusNotFound, "channel key %q not found", keyName)
		}
		if !key.Enabled {
			return out, newProbeError(http.StatusBadRequest, "channel key %q is disabled", keyName)
		}
	}

	var selectedGrant model.ChannelGrantConfig
	var selectedKey model.ChannelKeyConfig
	foundGrant := false
	modelHasGrant := false
	for _, grant := range detail.Grants {
		if grant.ModelName != modelName {
			continue
		}
		modelHasGrant = true
		if keyName != "" && grant.KeyName != keyName {
			continue
		}
		key, ok := keysByName[grant.KeyName]
		if !ok || !key.Enabled {
			continue
		}
		selectedGrant = grant
		selectedKey = key
		foundGrant = true
		break
	}
	if !foundGrant {
		switch {
		case !modelHasGrant:
			return out, newProbeError(http.StatusBadRequest, "channel model %q has no grant", modelName)
		case keyName != "":
			return out, newProbeError(http.StatusBadRequest, "channel model %q has no grant for key %q", modelName, keyName)
		default:
			return out, newProbeError(http.StatusBadRequest, "channel model %q has no enabled grant", modelName)
		}
	}

	var first model.Protocol
	if requested != 0 {
		if requested&(requested-1) != 0 || !isProbeProtocol(requested) {
			return out, newProbeError(http.StatusBadRequest, "invalid protocol %d", requested)
		}
		if selectedGrant.Protocols&requested == 0 {
			return out, newProbeError(http.StatusBadRequest, "channel grant does not support protocol %d", requested)
		}
		if requested == model.ProtocolOpenAIImage {
			return out, newProbeError(http.StatusBadRequest, "image protocol fingerprint is not supported")
		}
		first = requested
	} else {
		first = selectProbeProtocol(selectedGrant.Protocols)
		if first == 0 {
			return out, newProbeError(http.StatusBadRequest, "channel grant supports no protocol")
		}
		if first == model.ProtocolOpenAIImage {
			return out, newProbeError(http.StatusBadRequest, "image protocol fingerprint is not supported")
		}
	}
	out = fingerprintResolved{channel: channel, key: selectedKey, grant: selectedGrant, first: first}
	return out, nil
}

func normalizeFingerprintEffort(raw string) string {
	value := strings.TrimSpace(raw)
	if strings.EqualFold(value, "default") {
		return ""
	}
	if runes := []rune(value); len(runes) > 32 {
		value = string(runes[:32])
	}
	return value
}

func fingerprintAPI(protocol model.Protocol) (dubias.API, bool) {
	switch protocol {
	case model.ProtocolOpenAIChatCompletion:
		return dubias.APIChatCompletions, true
	case model.ProtocolOpenAIResponse:
		return dubias.APIResponses, true
	case model.ProtocolAnthropicMessage:
		return dubias.APIMessages, true
	default:
		return "", false
	}
}

func fingerprintEndpoint(channel model.Channel, protocol model.Protocol) string {
	base := strings.TrimRight(strings.TrimSpace(channel.BaseURL), "/")
	var path string
	switch protocol {
	case model.ProtocolOpenAIChatCompletion:
		path = strings.TrimSpace(channel.OpenAIChatCompletionPath)
		if path == "" {
			path = "/v1/chat/completions"
		}
	case model.ProtocolOpenAIResponse:
		path = strings.TrimSpace(channel.OpenAIResponsePath)
		if path == "" {
			path = "/v1/responses"
		}
	case model.ProtocolAnthropicMessage:
		path = strings.TrimSpace(channel.AnthropicMessagePath)
		if path == "" {
			path = "/v1/messages"
		}
	}
	if strings.HasPrefix(path, "http://") || strings.HasPrefix(path, "https://") {
		return path
	}
	if strings.HasPrefix(path, "/") {
		return base + path
	}
	return base + "/" + path
}

func fingerprintHeaders(channel model.Channel) map[string]string {
	headers := make(map[string]string, len(channel.CustomHeader))
	for _, header := range channel.CustomHeader {
		key := strings.TrimSpace(header.HeaderKey)
		if key == "" {
			continue
		}
		lower := strings.ToLower(key)
		if lower == "content-type" || lower == "accept" {
			continue
		}
		value := clientHeaderPlaceholder.ReplaceAllString(header.HeaderValue, "")
		headers[key] = value
	}
	return headers
}

func fingerprintParamOverride(channel model.Channel) (map[string]any, error) {
	raw := strings.TrimSpace(channel.ParamOverride)
	if raw == "" {
		return nil, nil
	}
	var overrides map[string]any
	if err := json.Unmarshal([]byte(raw), &overrides); err != nil {
		return nil, fmt.Errorf("invalid channel parameter override: %w", err)
	}
	for key := range overrides {
		if key == "model" || key == "stream" {
			delete(overrides, key)
		}
	}
	return overrides, nil
}

func fingerprintShouldFallback(result *dubias.DetectResult, current, next model.Protocol, declared model.Protocol) bool {
	if result == nil || result.Analysis != nil {
		return false
	}
	for _, sample := range result.Samples {
		if sample.State == "complete" || sample.State == "truncated" {
			return false
		}
	}
	for _, sample := range result.Samples {
		if sample.Error == nil {
			continue
		}
		text := *sample.Error
		status := fingerprintHTTPStatus(text)
		if status != 0 {
			body := strings.TrimPrefix(text, "HTTP "+strconv.Itoa(status))
			body = strings.TrimPrefix(body, ":")
			if isProtocolIncompatibilityStatus(status, body) {
				return true
			}
			if status == http.StatusUnauthorized || status == http.StatusForbidden {
				isCurrentAnthropic := current == model.ProtocolAnthropicMessage
				isNextAnthropic := next == model.ProtocolAnthropicMessage
				if isCurrentAnthropic && !isNextAnthropic {
					return true
				}
				if !isCurrentAnthropic && isNextAnthropic && declared&model.ProtocolAnthropicMessage != 0 {
					return true
				}
			}
			continue
		}
		if messageIndicatesProtocolIncompatibility(text) {
			return true
		}
	}
	return false
}

func fingerprintHTTPStatus(message string) int {
	trimmed := strings.TrimSpace(message)
	if !strings.HasPrefix(trimmed, "HTTP ") {
		return 0
	}
	rest := strings.TrimPrefix(trimmed, "HTTP ")
	for i := 0; i < len(rest); i++ {
		if rest[i] < '0' || rest[i] > '9' {
			if i == 0 {
				return 0
			}
			status, err := strconv.Atoi(rest[:i])
			if err != nil {
				return 0
			}
			return status
		}
	}
	status, err := strconv.Atoi(rest)
	if err != nil {
		return 0
	}
	return status
}

func fillFingerprintResult(result *accounttest.FingerprintResult, detect *dubias.DetectResult, detector *dubias.Detector) {
	fillFingerprintSamples(result, detect)
	result.MedianTTFTMS = medianInt64(result.Samples)
	if detect.Analysis == nil {
		result.Status = "failed"
		if detect.Error != nil && strings.TrimSpace(*detect.Error) != "" {
			result.Error = strings.TrimSpace(*detect.Error)
		} else {
			result.Error = "测试未能完成"
		}
		return
	}
	analysis := detect.Analysis
	result.Status = "completed"
	result.Decision = analysis.Decision
	result.PredictionID = analysis.Prediction
	result.PredictionName = analysis.PredictionName
	result.FamilyPrediction = analysis.FamilyPrediction
	result.FamilyPredictionName = analysis.FamilyPredictionName
	result.Probability = analysis.Probability
	result.ProbabilityStatus = analysis.ProbabilityStatus
	result.UsedOutputs = analysis.UsedOutputs
	result.Candidates = make([]accounttest.FingerprintCandidate, 0, len(analysis.Results))
	for _, candidate := range analysis.Results {
		result.Candidates = append(result.Candidates, accounttest.FingerprintCandidate{
			ModelID:     candidate.Model,
			Name:        candidate.DisplayName,
			Family:      candidate.Family,
			Score:       candidate.Score,
			Probability: candidate.Probability,
		})
	}
	if analysis.Sequence != nil {
		autocorrelation := analysis.Sequence.Autocorrelation
		smallStepShare := analysis.Sequence.SmallStepShare
		result.SequenceAutocorrelation = &autocorrelation
		result.SequenceSmallStepShare = &smallStepShare
	}

	claimedID, claimedFamily, claimedOK := detector.MatchModel(result.Model)
	if len(result.ResponseModels) > 1 {
		result.Warnings = append(result.Warnings, "response_model_changed")
	}
	if !claimedOK {
		result.Warnings = append(result.Warnings, "claimed_model_unlisted")
	}
	if analysis.UsedOutputs < 3 {
		result.Warnings = append(result.Warnings, "partial_samples")
	}
	if analysis.Decision == "scored" && analysis.Probability == nil {
		result.Warnings = append(result.Warnings, "calibration_unavailable")
	}
	if analysis.Decision == "not_model" {
		result.Warnings = append(result.Warnings, "sequence_rejected")
	}
	lowConfidence := analysis.Probability == nil || *analysis.Probability < 0.75
	if analysis.Decision != "not_model" && analysis.Decision != "unscorable" && claimedOK && lowConfidence {
		result.Warnings = append(result.Warnings, "low_confidence")
	}
	switch {
	case analysis.Decision == "not_model":
		result.MatchVerdict = "not_model"
	case analysis.Decision == "unscorable":
		result.MatchVerdict = "unscorable"
	case !claimedOK:
		result.MatchVerdict = "unlisted"
	case lowConfidence:
		result.MatchVerdict = "low_confidence"
	case analysis.Prediction == claimedID:
		result.MatchVerdict = "match"
	case analysis.FamilyPrediction == claimedFamily:
		result.MatchVerdict = "same_family"
	default:
		result.MatchVerdict = "mismatch"
	}
}

func fillFingerprintSamples(result *accounttest.FingerprintResult, detect *dubias.DetectResult) {
	if detect == nil {
		return
	}
	result.Samples = make([]accounttest.FingerprintSample, 0, len(detect.Samples))
	seenModels := make(map[string]struct{})
	for index, sample := range detect.Samples {
		status := sample.State
		switch status {
		case "complete", "truncated":
			status = "completed"
		}
		item := accounttest.FingerprintSample{
			Index:         index,
			Status:        status,
			ExpectedCount: sample.ExpectedCount,
			AcceptedCount: sample.Count,
			RawReply:      truncateUTF8(sample.RawText, fingerprintSampleRawLimit),
			Text:          sample.Text,
			TTFTMS:        sample.FirstByteMs,
		}
		if index < len(detect.Challenges) {
			item.Prompt = detect.Challenges[index].Prompt
			item.ExpectedCount = detect.Challenges[index].ExpectedCount
			item.Lang = detect.Challenges[index].Lang
		}
		if sample.ResponseModel != nil {
			item.ResponseModel = *sample.ResponseModel
			if item.ResponseModel != "" {
				if _, exists := seenModels[item.ResponseModel]; !exists {
					seenModels[item.ResponseModel] = struct{}{}
					result.ResponseModels = append(result.ResponseModels, item.ResponseModel)
				}
			}
		}
		if sample.ResponseID != nil {
			item.ResponseID = *sample.ResponseID
		}
		if sample.Error != nil {
			item.Error = *sample.Error
		}
		result.Samples = append(result.Samples, item)
	}
}

func medianInt64(samples []accounttest.FingerprintSample) *int64 {
	values := make([]float64, 0, len(samples))
	for _, sample := range samples {
		if sample.TTFTMS != nil {
			values = append(values, float64(*sample.TTFTMS))
		}
	}
	if len(values) == 0 {
		return nil
	}
	sort.Float64s(values)
	mid := (values[(len(values)-1)/2] + values[len(values)/2]) / 2
	value := int64(mid + 0.5)
	return &value
}

func truncateUTF8(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	cut := limit
	for cut > 0 && !utf8.RuneStart(text[cut]) {
		cut--
	}
	if cut <= 0 {
		cut = limit
	}
	return text[:cut] + "…"
}

func newFingerprintID() string {
	var buffer [8]byte
	if _, err := rand.Read(buffer[:]); err == nil {
		return hex.EncodeToString(buffer[:])
	}
	return fmt.Sprintf("%x", time.Now().UnixNano())
}

// ErrFingerprintCancelled is returned by helpers when the caller cancelled the run.
var ErrFingerprintCancelled = errors.New("fingerprint test cancelled")

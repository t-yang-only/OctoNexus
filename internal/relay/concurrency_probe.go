package relay

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/bestruirui/octopus/internal/model"
	"github.com/bestruirui/octopus/internal/op"
	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/tidwall/gjson"
)

const (
	concurrencyProbeDefaultMax = 10 // 默认一次性突发并发数, 兼顾常见单 Key 并发区间与上游友好度。
	concurrencyProbeHardMax    = 64 // 单次探测允许的最高并发数上限, 防止误操作压垮上游。
)

// 以下时间参数设为包级变量, 便于单元测试缩短等待耗时而不改探测算法。
var (
	concurrencyProbeRequestTimeout  = 25 * time.Second
	concurrencyProbeTotalTimeout    = 120 * time.Second
	concurrencyProbeHoldWindow      = 6 * time.Second // 突发轮中已建立的 2xx 流最多保持等待同波其余请求的时间, 覆盖真实模型 1-5s 首字延迟。
	concurrencyProbeBaselinePause   = 800 * time.Millisecond
	concurrencyProbeConfirmCooldown = 2 * time.Second // 突发轮触发限流后等待上游彻底释放槽位再跑确认轮。
)

// ConcurrencyProbeInput 描述一次渠道 Key 并发上限探测的输入参数。
// 支持两种来源:
// 1. 草稿态（Channel != nil 且 Key 非空）: 直接使用表单中的连接配置与凭据, 未保存也能测。
// 2. 已保存态（ChannelID > 0）: 按渠道 ID 与 KeyName 读取缓存配置与授权。
type ConcurrencyProbeInput struct {
	ChannelID int
	Channel   *model.ChannelConfig
	Key       string
	KeyName   string
	Model     string
	Protocol  model.Protocol
	MaxProbe  int
}

type probeWorkerOutcome int

const (
	workerOutcomeSuccess probeWorkerOutcome = iota
	workerOutcomeRateLimited
	workerOutcomeFailed
)

type probeWorkerResult struct {
	outcome      probeWorkerOutcome
	statusCode   int
	latencyMS    int64
	message      string
	incompatible bool
}

// ProbeChannelKeyConcurrency 采用「基线校验 -> 一次性并发突发 -> 确认复测」探测单个渠道 Key 的并发上限:
// 1. 单并发基线验证凭据与模型可用性, 并自动兼容锁定协议（Chat -> Responses -> Anthropic）;
// 2. 冷却释放后一次性并发突发 max_probe 个流式请求, 已接纳的流在途保持直至同波全部取得响应状态或保持窗口结束, 统计真实同时成功数 K;
// 3. 若 K == max_probe 则直接通过（>= max_probe）; 若 0 < K < max_probe, 冷却等待上游槽位彻底释放后以 K 并发再跑一轮确认。
// 探测不写请求日志、不累加统计、不触发运行态冷却, 且严格脱敏凭据明文。
func ProbeChannelKeyConcurrency(ctx context.Context, input ConcurrencyProbeInput) (model.ChannelConcurrencyProbeResult, error) {
	startedAll := time.Now()
	maxProbe := input.MaxProbe
	if maxProbe <= 0 {
		maxProbe = concurrencyProbeDefaultMax
	}
	if maxProbe > concurrencyProbeHardMax {
		maxProbe = concurrencyProbeHardMax
	}

	result := model.ChannelConcurrencyProbeResult{
		ChannelID: input.ChannelID,
		Model:     strings.TrimSpace(input.Model),
		KeyName:   strings.TrimSpace(input.KeyName),
		MaxProbe:  maxProbe,
		Waves:     make([]model.ChannelConcurrencyProbeWave, 0, 3),
		CheckedAt: time.Now().UTC(),
	}
	if ctx == nil {
		ctx = context.Background()
	}

	channel, channelKey, modelName, declaredProtocols, err := resolveConcurrencyProbeTarget(input)
	if err != nil {
		return result, err
	}
	result.Model = modelName
	result.KeyName = channelKey.Name

	firstProtocol, err := resolveConcurrencyFirstProtocol(input.Protocol, declaredProtocols)
	if err != nil {
		return result, err
	}
	result.Protocol = firstProtocol

	httpClient, closeIdle, err := resolveUpstreamClient(channel, &channelKey)
	if err != nil {
		return result, newProbeError(http.StatusBadRequest, "failed to resolve upstream client: %s", sanitizeProbeMessage(err.Error(), channelKey.Key))
	}
	if closeIdle != nil {
		defer closeIdle()
	}

	probeCtx, cancel := context.WithTimeout(ctx, concurrencyProbeTotalTimeout)
	defer cancel()

	// Step 0: 单并发基线验证并锁定实际可用协议, 避免凭据/模型错误时并发刷屏上游。
	candidates := buildProbeProtocolCandidates(firstProtocol, declaredProtocols)
	var (
		winningProtocol model.Protocol
		winningReq      *httpclient.Request
		baselineWave    model.ChannelConcurrencyProbeWave
		baselineOK      bool
	)
	for _, candidate := range candidates {
		req, buildErr := buildConcurrencyProbeRequest(probeCtx, channel, channelKey, modelName, candidate)
		if buildErr != nil {
			return result, buildErr
		}
		wave, singleIncompatible := runConcurrencyWave(probeCtx, httpClient, req, channelKey.Key, 1)
		baselineWave = wave
		winningProtocol = candidate
		winningReq = req
		if wave.Succeeded == 1 {
			baselineOK = true
			break
		}
		if !singleIncompatible {
			break
		}
	}

	result.Protocol = winningProtocol
	result.Waves = append(result.Waves, baselineWave)
	if !baselineOK {
		result.OK = false
		result.RecommendedConcurrency = 0
		result.Message = baselineWave.SampleError
		if result.Message == "" {
			result.Message = "baseline probe failed"
		}
		result.ElapsedMS = time.Since(startedAll).Milliseconds()
		result.CheckedAt = time.Now().UTC()
		return result, nil
	}

	result.OK = true
	if maxProbe <= 1 {
		result.RecommendedConcurrency = 1
		result.ReachedCeiling = true
		result.ElapsedMS = time.Since(startedAll).Milliseconds()
		result.CheckedAt = time.Now().UTC()
		return result, nil
	}

	// 等基线请求的槽位释放后再发起一次性突发。
	if !sleepWithContext(probeCtx, concurrencyProbeBaselinePause) {
		result.RecommendedConcurrency = 1
		result.Message = "probe canceled before burst"
		result.ElapsedMS = time.Since(startedAll).Milliseconds()
		result.CheckedAt = time.Now().UTC()
		return result, nil
	}

	// Step 1: 一次性并发突发 maxProbe 个请求, 统计真实同时接纳的并发数 K。
	burstWave, _ := runConcurrencyWave(probeCtx, httpClient, winningReq, channelKey.Key, maxProbe)
	result.Waves = append(result.Waves, burstWave)

	if burstWave.Succeeded >= maxProbe {
		result.RecommendedConcurrency = maxProbe
		result.ReachedCeiling = true
		result.ElapsedMS = time.Since(startedAll).Milliseconds()
		result.CheckedAt = time.Now().UTC()
		return result, nil
	}

	observed := burstWave.Succeeded
	if observed <= 1 {
		// 突发轮仅 1 个（或 0 个）成功, 基线已确认单并发可用。
		result.RecommendedConcurrency = 1
		result.ReachedCeiling = false
		if observed == 0 && burstWave.SampleError != "" {
			result.Message = burstWave.SampleError
		}
		result.ElapsedMS = time.Since(startedAll).Milliseconds()
		result.CheckedAt = time.Now().UTC()
		return result, nil
	}

	// Step 2: 冷却等待突发轮的连接与限流桶释放, 再用 observed 并发跑一轮确认。
	if !sleepWithContext(probeCtx, concurrencyProbeConfirmCooldown) {
		result.RecommendedConcurrency = observed
		result.Message = "probe canceled before confirmation"
		result.ElapsedMS = time.Since(startedAll).Milliseconds()
		result.CheckedAt = time.Now().UTC()
		return result, nil
	}

	confirmWave, _ := runConcurrencyWave(probeCtx, httpClient, winningReq, channelKey.Key, observed)
	result.Waves = append(result.Waves, confirmWave)

	if confirmWave.Succeeded >= observed {
		result.RecommendedConcurrency = observed
	} else if confirmWave.Succeeded >= 1 {
		result.RecommendedConcurrency = confirmWave.Succeeded
	} else {
		result.RecommendedConcurrency = 1
		if confirmWave.SampleError != "" {
			result.Message = confirmWave.SampleError
		}
	}
	result.ReachedCeiling = false
	if probeCtx.Err() != nil && result.Message == "" {
		result.Message = "probe stopped early: " + probeCtx.Err().Error()
	}
	result.ElapsedMS = time.Since(startedAll).Milliseconds()
	result.CheckedAt = time.Now().UTC()
	return result, nil
}

// resolveConcurrencyProbeTarget 根据草稿配置或已保存渠道解析出目标渠道、凭据、模型与协议集合。
func resolveConcurrencyProbeTarget(input ConcurrencyProbeInput) (model.Channel, model.ChannelKey, string, model.Protocol, error) {
	inlineKey := strings.TrimSpace(input.Key)
	if input.Channel != nil && inlineKey != "" {
		cfg := *input.Channel
		cfg.BaseURL = strings.TrimSpace(cfg.BaseURL)
		cfg.ChannelProxy = strings.TrimSpace(cfg.ChannelProxy)
		cfg.ParamOverride = strings.TrimSpace(cfg.ParamOverride)
		if cfg.BaseURL == "" {
			return model.Channel{}, model.ChannelKey{}, "", 0, newProbeError(http.StatusBadRequest, "channel base url is required")
		}
		modelName := strings.TrimSpace(input.Model)
		if modelName == "" {
			return model.Channel{}, model.ChannelKey{}, "", 0, newProbeError(http.StatusBadRequest, "model is required for concurrency probe")
		}
		keyName := strings.TrimSpace(input.KeyName)
		if keyName == "" {
			keyName = "default"
		}
		ch := model.Channel{ID: input.ChannelID, ChannelConfig: cfg}
		ck := model.ChannelKey{
			ChannelID: input.ChannelID,
			ChannelKeyConfig: model.ChannelKeyConfig{
				Name:    keyName,
				Key:     inlineKey,
				Enabled: true,
			},
		}
		declared := input.Protocol
		if declared == 0 {
			declared = model.ProtocolOpenAIChatCompletion | model.ProtocolOpenAIResponse | model.ProtocolAnthropicMessage
		}
		return ch, ck, modelName, declared, nil
	}

	if input.ChannelID <= 0 {
		return model.Channel{}, model.ChannelKey{}, "", 0, newProbeError(http.StatusBadRequest, "channel id or inline channel config is required")
	}

	channel, err := op.ChannelGet(input.ChannelID)
	if err != nil {
		return model.Channel{}, model.ChannelKey{}, "", 0, newProbeError(http.StatusNotFound, "channel not found")
	}
	detail, err := op.ChannelDetailGet(input.ChannelID)
	if err != nil {
		return model.Channel{}, model.ChannelKey{}, "", 0, newProbeError(http.StatusNotFound, "channel not found")
	}

	keyName := strings.TrimSpace(input.KeyName)
	var selectedKey model.ChannelKeyConfig
	foundKey := false
	for _, k := range detail.Keys {
		if keyName != "" {
			if k.Name == keyName {
				selectedKey = k
				foundKey = true
				break
			}
		} else if k.Enabled {
			selectedKey = k
			foundKey = true
			break
		}
	}
	if !foundKey {
		if keyName != "" {
			return model.Channel{}, model.ChannelKey{}, "", 0, newProbeError(http.StatusNotFound, "channel key %q not found", keyName)
		}
		return model.Channel{}, model.ChannelKey{}, "", 0, newProbeError(http.StatusBadRequest, "channel has no enabled key")
	}
	if strings.TrimSpace(selectedKey.Key) == "" {
		return model.Channel{}, model.ChannelKey{}, "", 0, newProbeError(http.StatusBadRequest, "channel key %q is empty", selectedKey.Name)
	}

	modelName := strings.TrimSpace(input.Model)
	var declaredProtocols model.Protocol
	if modelName != "" {
		if !containsString(detail.Models, modelName) {
			return model.Channel{}, model.ChannelKey{}, "", 0, newProbeError(http.StatusNotFound, "channel model %q not found", modelName)
		}
		for _, grant := range detail.Grants {
			if grant.ModelName == modelName && grant.KeyName == selectedKey.Name {
				declaredProtocols = grant.Protocols
				break
			}
		}
	} else {
		// 未指定模型时, 排除图片/视频/音频/向量等非对话模型, 并优先挑选 DeepSeek/Flash/Mini/Haiku 等低价快速对话模型。
		grantProtocolsByModel := make(map[string]model.Protocol, len(detail.Grants))
		grantedCandidates := make([]string, 0, len(detail.Grants))
		for _, grant := range detail.Grants {
			if grant.KeyName != selectedKey.Name {
				continue
			}
			if nonImageProtocols(grant.Protocols) == 0 {
				continue
			}
			grantProtocolsByModel[grant.ModelName] = grant.Protocols
			grantedCandidates = append(grantedCandidates, grant.ModelName)
		}
		if picked := selectPreferredConcurrencyModel(grantedCandidates); picked != "" {
			modelName = picked
			declaredProtocols = grantProtocolsByModel[picked]
		} else if picked := selectPreferredConcurrencyModel(detail.Models); picked != "" {
			modelName = picked
		}
		if modelName == "" {
			return model.Channel{}, model.ChannelKey{}, "", 0, newProbeError(http.StatusBadRequest, "channel has no chat model available for concurrency probe")
		}
	}

	if declaredProtocols == 0 {
		declaredProtocols = model.ProtocolOpenAIChatCompletion | model.ProtocolOpenAIResponse | model.ProtocolAnthropicMessage
	}

	return channel, model.ChannelKey{ChannelID: input.ChannelID, ChannelKeyConfig: selectedKey}, modelName, declaredProtocols, nil
}

// isNonChatModelName 识别图片、视频、音频、向量、重排、审核等不适合并发对话测试的模型名。
func isNonChatModelName(name string) bool {
	lower := strings.ToLower(strings.TrimSpace(name))
	if lower == "" {
		return true
	}
	for _, kw := range []string{
		"dall-e", "dalle", "gpt-image", "flux", "midjourney", "imagen", "ideogram",
		"stable-diffusion", "sdxl", "sd3", "cogview", "wanx", "kolors", "recraft",
		"seedream", "jimeng", "kandinsky", "playground-v", "-image", "_image", "/image", "image-",
		"sora", "veo", "kling", "runway", "luma", "vidu", "seedance", "cogvideo", "hailuo", "video",
		"whisper", "tts", "transcribe", "speech", "audio", "realtime", "sensevoice", "cosyvoice",
		"embedding", "embed", "bge-", "rerank", "moderation", "ocr",
	} {
		if strings.Contains(lower, kw) {
			return true
		}
	}
	return false
}

// scoreCheapChatModel 为候选模型打分: 分越高越适合作为默认测并发模型（优先 DeepSeek 等便宜快速对话模型, 避开昂贵/慢速推理模型）。
func scoreCheapChatModel(name string) int {
	lower := strings.ToLower(strings.TrimSpace(name))
	if isNonChatModelName(lower) {
		return -1000
	}
	score := 100
	// 最优先: DeepSeek 非推理聊天模型（极便宜且稳定）
	if strings.Contains(lower, "deepseek") {
		if strings.Contains(lower, "chat") || strings.Contains(lower, "v3") || strings.Contains(lower, "v2") {
			score += 90
		} else if !strings.Contains(lower, "r1") && !strings.Contains(lower, "reasoner") {
			score += 70
		} else {
			score += 15
		}
	}
	// 高优先: 便宜/轻量/快速对话模型
	for _, cheap := range []string{
		"flash-lite", "flash", "nano", "mini", "haiku", "turbo", "lite", "air", "fast",
		"qwen-turbo", "qwen-plus", "glm-4-flash", "glm-4.5-air", "doubao-lite", "kimi-k2", "minimax",
	} {
		if strings.Contains(lower, cheap) {
			score += 55
			break
		}
	}
	for _, small := range []string{"-3b", "-4b", "-7b", "-8b", "-9b", "-14b"} {
		if strings.Contains(lower, small) {
			score += 30
			break
		}
	}
	// 降低昂贵旗舰或慢速思考模型的默认优先级
	for _, pricey := range []string{"opus", "o1", "o3", "ultra", "max", "thinking", "reasoner", "-r1", "pro-preview", "405b", "codex"} {
		if strings.Contains(lower, pricey) {
			score -= 45
		}
	}
	return score
}

// selectPreferredConcurrencyModel 从候选模型中自动挑选最便宜可靠的对话模型; 若全是非对话模型则返回空串。
func selectPreferredConcurrencyModel(models []string) string {
	bestName := ""
	bestScore := -1
	for _, name := range models {
		score := scoreCheapChatModel(name)
		if score > bestScore {
			bestScore = score
			bestName = name
		}
	}
	return bestName
}

func nonImageProtocols(protocols model.Protocol) model.Protocol {
	return protocols & (model.ProtocolOpenAIChatCompletion | model.ProtocolOpenAIResponse | model.ProtocolAnthropicMessage)
}

func resolveConcurrencyFirstProtocol(explicit model.Protocol, declared model.Protocol) (model.Protocol, error) {
	if explicit != 0 {
		if explicit&(explicit-1) != 0 || !isProbeProtocol(explicit) {
			return 0, newProbeError(http.StatusBadRequest, "invalid protocol %d", explicit)
		}
		if explicit == model.ProtocolOpenAIImage {
			return 0, newProbeError(http.StatusBadRequest, "image protocol concurrency probe is not supported")
		}
		return explicit, nil
	}
	first := selectProbeProtocol(nonImageProtocols(declared))
	if first == 0 {
		if declared&model.ProtocolOpenAIImage != 0 {
			return 0, newProbeError(http.StatusBadRequest, "image protocol concurrency probe is not supported")
		}
		return model.ProtocolOpenAIChatCompletion, nil
	}
	return first, nil
}

// buildConcurrencyProbeRequest 构造并发探测所用的流式轻量请求模板, 并应用认证头、自定义头与参数覆盖。
func buildConcurrencyProbeRequest(ctx context.Context, channel model.Channel, channelKey model.ChannelKey, modelName string, protocol model.Protocol) (*httpclient.Request, error) {
	outbound, err := buildOutboundTransformer(channel, channelKey, protocol)
	if err != nil {
		return nil, newProbeError(http.StatusBadRequest, "failed to build probe transformer: %s", sanitizeProbeMessage(err.Error(), channelKey.Key))
	}
	request, err := outbound.TransformRequest(ctx, newConcurrencyProbeLLMRequest(modelName, protocol))
	if err != nil {
		return nil, newProbeError(http.StatusBadRequest, "failed to build probe request: %s", sanitizeProbeMessage(err.Error(), channelKey.Key))
	}
	request, err = httpclient.FinalizeAuthHeaders(request)
	if err != nil {
		return nil, newProbeError(http.StatusBadRequest, "failed to apply probe authentication: %s", sanitizeProbeMessage(err.Error(), channelKey.Key))
	}
	if request.Headers == nil {
		request.Headers = make(http.Header)
	}
	if err := applyChannelConfig(channel, request); err != nil {
		return nil, newProbeError(http.StatusBadRequest, "failed to apply channel config: %s", sanitizeProbeMessage(err.Error(), channelKey.Key))
	}
	return request, nil
}

// newConcurrencyProbeLLMRequest 构造轻量流式探测请求: 生成约几十个 token 确保真实流式在途重叠, 同时成本极低。
func newConcurrencyProbeLLMRequest(modelName string, protocol model.Protocol) *llm.Request {
	prompt := "Count from 1 to 25 separated by spaces."
	maxTokens := int64(64)
	stream := true
	request := &llm.Request{
		Model:  modelName,
		Stream: &stream,
		Messages: []llm.Message{{
			Role:    "user",
			Content: llm.MessageContent{Content: &prompt},
		}},
	}
	if protocol == model.ProtocolOpenAIResponse {
		request.MaxCompletionTokens = &maxTokens
	} else {
		request.MaxTokens = &maxTokens
	}
	return request
}

// runConcurrencyWave 同时释放 concurrency 个请求, 并在收到 2xx 流式首包后保持在途连接直至同波所有请求都得到响应状态
// （或达到保持窗口上限）, 使同一波请求真实重叠在服务端并发计数器中, 然后立刻断开释放。
func runConcurrencyWave(ctx context.Context, client *http.Client, reqTemplate *httpclient.Request, secret string, concurrency int) (model.ChannelConcurrencyProbeWave, bool) {
	wave := model.ChannelConcurrencyProbeWave{Concurrency: concurrency}
	results := make([]probeWorkerResult, concurrency)

	startBarrier := make(chan struct{})
	allResponded := make(chan struct{})
	var remaining atomic.Int32
	remaining.Store(int32(concurrency))

	markResponded := func() {
		if remaining.Add(-1) == 0 {
			close(allResponded)
		}
	}

	var wg sync.WaitGroup
	wg.Add(concurrency)
	for i := 0; i < concurrency; i++ {
		go func(idx int) {
			defer wg.Done()
			<-startBarrier
			results[idx] = executeConcurrencyWorker(ctx, client, reqTemplate, secret, concurrency > 1, markResponded, allResponded)
		}(i)
	}
	close(startBarrier)
	wg.Wait()

	var totalLatency int64
	singleIncompatible := false
	for i, item := range results {
		totalLatency += item.latencyMS
		if item.latencyMS > wave.MaxLatencyMS {
			wave.MaxLatencyMS = item.latencyMS
		}
		if i == 0 && concurrency == 1 {
			singleIncompatible = item.incompatible
		}
		switch item.outcome {
		case workerOutcomeSuccess:
			wave.Succeeded++
		case workerOutcomeRateLimited:
			wave.RateLimited++
			if wave.SampleError == "" && item.message != "" {
				wave.SampleError = item.message
			}
		default:
			wave.Failed++
			if wave.SampleError == "" && item.message != "" {
				wave.SampleError = item.message
			}
		}
	}
	if concurrency > 0 {
		wave.AvgLatencyMS = totalLatency / int64(concurrency)
	}
	return wave, singleIncompatible
}

func executeConcurrencyWorker(
	parentCtx context.Context,
	client *http.Client,
	reqTemplate *httpclient.Request,
	secret string,
	holdStream bool,
	markResponded func(),
	allResponded <-chan struct{},
) probeWorkerResult {
	responded := false
	finishResponse := func() {
		if !responded {
			responded = true
			markResponded()
		}
	}
	defer finishResponse()

	workerCtx, cancel := context.WithTimeout(parentCtx, concurrencyProbeRequestTimeout)
	defer cancel()

	rawReq, err := httpclient.BuildHttpRequest(workerCtx, cloneHTTPClientRequest(reqTemplate))
	if err != nil {
		return probeWorkerResult{
			outcome: workerOutcomeFailed,
			message: sanitizeProbeMessage("build probe request failed: "+err.Error(), secret),
		}
	}
	rawReq.Header.Set("Accept", "text/event-stream, application/json")
	rawReq.Header.Set("Cache-Control", "no-cache")

	startedAt := time.Now()
	resp, err := client.Do(rawReq)
	if err != nil {
		latency := time.Since(startedAt).Milliseconds()
		return classifyWorkerError(workerCtx, parentCtx, err, latency, secret)
	}
	defer resp.Body.Close()

	// 非 2xx: 读取错误摘要并判定是否属于限流/并发上限或协议不兼容。
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		bodyBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		latency := time.Since(startedAt).Milliseconds()
		bodyText := string(bodyBytes)
		msg := formatUpstreamStatusMessage(resp.StatusCode, bodyText, secret)
		outcome := workerOutcomeFailed
		if isConcurrencyOrRateLimit(resp.StatusCode, bodyText) {
			outcome = workerOutcomeRateLimited
		}
		return probeWorkerResult{
			outcome:      outcome,
			statusCode:   resp.StatusCode,
			latencyMS:    latency,
			message:      msg,
			incompatible: isProtocolIncompatibilityStatus(resp.StatusCode, bodyText),
		}
	}

	contentType := strings.ToLower(resp.Header.Get("Content-Type"))
	if strings.Contains(contentType, "text/event-stream") {
		errMsg, isLimit, incompatible, streamOK := inspectSSEAdmission(resp.Body, secret)
		latency := time.Since(startedAt).Milliseconds()
		if !streamOK {
			outcome := workerOutcomeFailed
			if isLimit {
				outcome = workerOutcomeRateLimited
			}
			return probeWorkerResult{
				outcome:      outcome,
				statusCode:   resp.StatusCode,
				latencyMS:    latency,
				message:      errMsg,
				incompatible: incompatible,
			}
		}
		finishResponse()
		// 保持流式连接打开, 等待同波其他请求全部取得响应状态或保持窗口到期后再断开, 确保真实同时在途并发。
		if holdStream && concurrencyProbeHoldWindow > 0 {
			timer := time.NewTimer(concurrencyProbeHoldWindow)
			select {
			case <-allResponded:
			case <-timer.C:
			case <-workerCtx.Done():
			}
			timer.Stop()
		}
		cancel()
		return probeWorkerResult{
			outcome:    workerOutcomeSuccess,
			statusCode: resp.StatusCode,
			latencyMS:  latency,
		}
	}

	// 非流式 2xx 响应: 检查是否以 200 返回了错误 JSON 负载。
	bodyBytes, readErr := io.ReadAll(io.LimitReader(resp.Body, 8192))
	latency := time.Since(startedAt).Milliseconds()
	if readErr != nil && !errors.Is(readErr, io.EOF) {
		return classifyWorkerError(workerCtx, parentCtx, readErr, latency, secret)
	}
	if errMsg, isLimit, incompatible := inspectJSONErrorPayload(bodyBytes, secret); errMsg != "" {
		outcome := workerOutcomeFailed
		if isLimit {
			outcome = workerOutcomeRateLimited
		}
		return probeWorkerResult{
			outcome:      outcome,
			statusCode:   resp.StatusCode,
			latencyMS:    latency,
			message:      errMsg,
			incompatible: incompatible,
		}
	}
	return probeWorkerResult{
		outcome:    workerOutcomeSuccess,
		statusCode: resp.StatusCode,
		latencyMS:  latency,
	}
}

// inspectSSEAdmission 读取 SSE 首条有意义的数据帧, 确认上游已真正接纳该并发请求而非以 200 下发限流/报错事件。
func inspectSSEAdmission(body io.Reader, secret string) (errMsg string, isLimit bool, incompatible bool, ok bool) {
	scanner := bufio.NewScanner(io.LimitReader(body, 64*1024))
	buf := make([]byte, 0, 8192)
	scanner.Buffer(buf, 64*1024)
	sawEventError := false
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "event:") {
			eventName := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(line, "event:")))
			if eventName == "error" || strings.HasSuffix(eventName, ".failed") {
				sawEventError = true
			}
			continue
		}
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		payload := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if payload == "" {
			continue
		}
		if payload == "[DONE]" {
			return "", false, false, true
		}
		if msg, limit, incompat := inspectJSONErrorPayload([]byte(payload), secret); msg != "" {
			return msg, limit, incompat, false
		}
		if sawEventError {
			msg := sanitizeProbeMessage(payload, secret)
			return msg, isConcurrencyOrRateLimit(0, payload), isProtocolIncompatibilityStatus(http.StatusBadRequest, payload), false
		}
		return "", false, false, true
	}
	if err := scanner.Err(); err != nil {
		msg := sanitizeProbeMessage("stream read failed: "+err.Error(), secret)
		return msg, isConcurrencyOrRateLimit(0, err.Error()), false, false
	}
	return "", false, false, !sawEventError
}

// inspectJSONErrorPayload 检查 200 JSON / SSE 帧是否包含显式 error 字段。
func inspectJSONErrorPayload(body []byte, secret string) (errMsg string, isLimit bool, incompatible bool) {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return "", false, false
	}
	errVal := gjson.GetBytes(trimmed, "error")
	if !errVal.Exists() || errVal.Type == gjson.Null || errVal.Raw == "false" || errVal.Raw == `""` {
		// Responses API 的失败事件形态: {"type":"response.failed","response":{"error":{...}}}
		if gjson.GetBytes(trimmed, "type").String() == "response.failed" {
			nested := gjson.GetBytes(trimmed, "response.error")
			if nested.Exists() && nested.Type != gjson.Null {
				errVal = nested
			}
		} else {
			return "", false, false
		}
	}
	rawText := errVal.Get("message").String()
	if rawText == "" {
		rawText = errVal.String()
	}
	if rawText == "" {
		rawText = string(trimmed)
	}
	msg := sanitizeProbeMessage("upstream error: "+rawText, secret)
	return msg, isConcurrencyOrRateLimit(0, rawText), isProtocolIncompatibilityStatus(http.StatusBadRequest, rawText)
}

func classifyWorkerError(workerCtx, parentCtx context.Context, err error, latency int64, secret string) probeWorkerResult {
	switch {
	case errors.Is(err, context.Canceled) || errors.Is(parentCtx.Err(), context.Canceled):
		return probeWorkerResult{outcome: workerOutcomeFailed, latencyMS: latency, message: "probe request canceled"}
	case errors.Is(err, context.DeadlineExceeded) || errors.Is(workerCtx.Err(), context.DeadlineExceeded):
		return probeWorkerResult{outcome: workerOutcomeFailed, latencyMS: latency, message: "probe request timed out"}
	default:
		msg := sanitizeProbeMessage("probe request failed: "+err.Error(), secret)
		outcome := workerOutcomeFailed
		if isConcurrencyOrRateLimit(0, err.Error()) {
			outcome = workerOutcomeRateLimited
		}
		return probeWorkerResult{outcome: outcome, latencyMS: latency, message: msg}
	}
}

func formatUpstreamStatusMessage(statusCode int, body, secret string) string {
	status := fmt.Sprintf("%d", statusCode)
	if text := http.StatusText(statusCode); text != "" {
		status += " " + text
	}
	message := "upstream responded " + status
	if snippet := sanitizeProbeMessage(body, secret); snippet != "" {
		message += ": " + snippet
	}
	return sanitizeProbeMessage(message, secret)
}

// isConcurrencyOrRateLimit 判定响应状态码或正文是否代表并发上限/速率限制/过载拒绝。
func isConcurrencyOrRateLimit(statusCode int, body string) bool {
	if statusCode == http.StatusTooManyRequests || statusCode == http.StatusServiceUnavailable || statusCode == 529 {
		return true
	}
	lower := strings.ToLower(body)
	for _, keyword := range []string{
		"rate limit",
		"rate_limit",
		"too many request",
		"concurren",
		"overloaded",
		"throttl",
		"capacity",
		"rpm",
		"qps",
		"tpm",
		"limit exceeded",
		"max_concurrency",
		"too busy",
		"并发",
		"限流",
		"频率",
		"请求过多",
	} {
		if strings.Contains(lower, keyword) {
			return true
		}
	}
	return false
}

func sleepWithContext(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

// cloneHTTPClientRequest 为并发 worker 拷贝独立的请求结构与 Header map,
// 避免 BuildHttpRequest 在多协程下并发读写同一个 Headers map 触发 panic。
func cloneHTTPClientRequest(src *httpclient.Request) *httpclient.Request {
	if src == nil {
		return nil
	}
	cloned := *src
	if src.Headers != nil {
		cloned.Headers = src.Headers.Clone()
	}
	if src.Auth != nil {
		authCopy := *src.Auth
		cloned.Auth = &authCopy
	}
	return &cloned
}

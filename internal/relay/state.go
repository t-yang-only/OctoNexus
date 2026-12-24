package relay

import (
	"context"
	"net/http"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/bestruirui/octopus/internal/model"
	"github.com/bestruirui/octopus/internal/op"
	"github.com/bestruirui/octopus/internal/price"
	"github.com/looplj/axonhub/llm"
)

// 客户端请求在转发过程中的当前状态。
type Status string

const (
	StatusRunning   Status = "running"   // 循环中: 正在选目标, 等待或请求上游。
	StatusCommitted Status = "committed" // 首字节已写出客户端, 此后不可再重试。
	StatusSuccess   Status = "success"   // 响应已完整交付客户端。
	StatusFailed    Status = "failed"    // 请求以错误结束。
	StatusCanceled  Status = "canceled"  // 客户端提前断开或取消。
)

// 客户端请求的完整进程内状态, 同时作为状态流的消息形状; 上半部分在请求到达时写入并在结束时定稿, 下半部分每轮循环覆盖。
type RequestState struct {
	ID                    uint64         `json:"id"`                                // 请求在当前进程内的唯一标识。
	Status                Status         `json:"status"`                            // 请求当前状态。
	StartedAt             time.Time      `json:"started_at"`                        // 请求到达时间。
	Duration              time.Duration  `json:"duration"`                          // 请求从到达到结束的总耗时, 未结束时为零。
	FirstTokenDuration    time.Duration  `json:"first_token_duration"`              // 流式正确响应轮次开始到首字节提交的耗时, 非流式响应为零。
	StreamDuration        time.Duration  `json:"stream_duration"`                   // 流式响应从首字节提交到响应结束的耗时, 非流式响应为零。
	ResponseDuration      time.Duration  `json:"response_duration"`                 // 非流式正确响应轮次开始到完整响应提交的耗时, 流式响应为零。
	Model                 string         `json:"model"`                             // 客户端请求的模型名称, 即分组名称。
	ClientReasoningEffort string         `json:"client_reasoning_effort,omitempty"` // 客户端入站解析出的原始思考等级, 整次请求固定不变。
	ReasoningEffort       string         `json:"reasoning_effort"`                  // 本轮生效的上游思考等级, 含渠道 ParamOverride 覆盖。
	Protocol              model.Protocol `json:"protocol"`                          // 客户端请求使用的协议, 由入站格式定出, 单个协议位而非掩码组合。
	GroupID               int            `json:"group_id"`                          // 承载本请求的分组 ID, 供界面按主键直接定位分组而不必按名称回查。
	APIKeyName            string         `json:"api_key_name"`                      // 发起请求时的 API Key 名称。
	ClientIP              string         `json:"client_ip,omitempty"`               // 发起请求的客户端 IP。
	ClientType            string         `json:"client_type,omitempty"`             // 归类后的客户端类型。
	UserAgent             string         `json:"user_agent,omitempty"`              // 客户端原始 User-Agent。
	Usage                 llm.Usage      `json:"usage"`                             // 请求结束时写入的展示用量。
	Cost                  float64        `json:"cost"`                              // 请求结束时写入的累计费用。
	OutputChars           int            `json:"output_chars"`                      // 流式过程中按事件数量估算并实时累计的输出字符数, 仅用于界面展示, 不参与结算。

	Round            int            `json:"round"`                  // 最新一轮循环的递增序号, 人工中止按此匹配以免误杀下一轮。
	RoundStartedAt   time.Time      `json:"round_started_at"`       // 最新一轮上游请求的开始时间。
	TargetChannelKey string         `json:"target_channel_key"`     // 最新一轮选中的渠道名称和 Key 名称, 以空格分隔。
	TargetModel      string         `json:"target_model"`           // 最新一轮实际请求上游的模型名称。
	TargetProtocol   model.Protocol `json:"target_protocol"`        // 最新一轮实际请求上游的协议, 与 Protocol 不同即本轮做了跨协议转换; 0 表示尚未选出。
	ChannelID        int            `json:"channel_id,omitempty"`   // 最新一轮选中渠道的 ID, 供持久化日志按渠道筛选。
	ChannelName      string         `json:"channel_name,omitempty"` // 最新一轮选中渠道的名称快照。
	KeyID            int            `json:"key_id,omitempty"`       // 最新一轮选中渠道凭据的 ID, 供 Token 监控按凭据聚合。
	KeyName          string         `json:"key_name,omitempty"`     // 最新一轮选中渠道凭据的名称快照。
	Sending          bool           `json:"sending"`                // 最新一轮是否仍在等待上游响应。
	Error            string         `json:"error,omitempty"`        // 最新一轮的失败原因, 请求结束后即为最终错误。

	requestBody             string // 客户端原始请求体, 体积大故不进状态流, 由独立接口按需拉取。
	responseBody            string // 聚合后的完整最终响应体, 同样按需拉取。
	effectiveRequestBody    string // 实际发往上游的最终请求体, 体积大故不进状态流。
	effectiveRequestHeaders string // 实际发往上游的请求头, 已脱敏后保存。
	effectiveRequestURL     string // 实际发往上游的请求地址, 查询参数已脱敏。
	upstreamResponseBody    string // 上游返回的原始响应体, 用于诊断协议转换问题。
	apiKeyID                int    // 发起请求的 API Key ID, 用于请求完成后的归属统计。

	requestCtx    context.Context    // 请求级上下文, 同时约束等待、当前轮次和后续重试。
	requestCancel context.CancelFunc // 中止整个请求, 同时打断等待、当前轮次和后续重试。
	roundCancel   context.CancelFunc // 中止最新一轮上游请求, 仅在该轮等待响应期间非空。
	lastPublish   time.Time          // 上次向状态流发布快照的时间, 输出字符数按此节流发布。
	streamStarted time.Time          // 流式响应首字节提交时间, 用于计算实际流式传输耗时。
}

const contextSeparator = " · "                       // 渠道名与凭据名的展示分隔符, 界面与日志共用。
const streamBuffer = 16                              // 单个状态流连接的非阻塞消息缓冲容量。
const maxFinished = 50                               // 进程内最多保留的已结束请求数量。
const outputPublishInterval = 500 * time.Millisecond // 输出字符数实时推送的最短发布间隔。

var (
	idSeq    atomic.Uint64                          // 进程内严格递增的请求 ID。
	mu       sync.Mutex                             // 全部共享状态的互斥锁。
	requests = make(map[uint64]*RequestState)       // 按请求 ID 保存的全部请求状态。
	watchers = make(map[chan RequestState]struct{}) // 全部状态流 SSE 连接。
)

// newRequestState 分配请求 ID 并登记初始运行状态; 返回的记录是本请求后续全部状态写入的入口。
func newRequestState(ctx context.Context, modelName, reasoningEffort string, groupID int, protocol model.Protocol, body string, apiKeyID int, clientInfos ...ClientInfo) *RequestState {
	requestCtx, requestCancel := context.WithCancel(ctx)
	mu.Lock()
	defer mu.Unlock()

	effort := normalizeReasoningEffort(reasoningEffort)
	var clientInfo ClientInfo
	if len(clientInfos) > 0 {
		clientInfo = clientInfos[0]
	}
	request := &RequestState{
		ID:                    idSeq.Add(1),
		Status:                StatusRunning,
		StartedAt:             time.Now(),
		Model:                 modelName,
		ClientReasoningEffort: effort,
		ReasoningEffort:       effort,
		Protocol:              protocol,
		GroupID:               groupID,
		ClientIP:              clientInfo.IP,
		ClientType:            clientInfo.ClientType,
		UserAgent:             clientInfo.UserAgent,
		requestBody:           body,
		apiKeyID:              apiKeyID,
		requestCtx:            requestCtx,
		requestCancel:         requestCancel,
	}
	// 登记时保存名称快照, 查询失败时留空。
	if apiKey, err := op.APIKeyGet(apiKeyID, ctx); err == nil {
		request.APIKeyName = apiKey.Name
	}
	requests[request.ID] = request
	publishRequestLocked(request)
	return request
}

// startRound 记录本轮选中的目标并进入上游请求, cancel 供人工中止本轮, 返回递增的轮次序号。
// 每轮开始时思考等级重置为客户端原始值, 避免上一轮的渠道覆盖残留到下一轮。
// keyID 为可选参数以兼容旧调用点: 传入时记录本轮渠道凭据主键, 未传则清零避免上一轮残留。
func (r *RequestState) startRound(cancel context.CancelFunc, channelID int, channelName, keyName, modelName string, protocol model.Protocol, keyIDs ...int) int {
	mu.Lock()
	defer mu.Unlock()

	r.Round++
	r.RoundStartedAt = time.Now()
	r.OutputChars = 0 // 新一轮从头计数, 避免累计上一轮未提交的输出。
	r.lastPublish = time.Time{}
	r.ChannelID = channelID
	r.ChannelName = channelName
	r.KeyID = 0
	if len(keyIDs) > 0 {
		r.KeyID = keyIDs[0]
	}
	r.KeyName = keyName
	r.TargetChannelKey = channelName + contextSeparator + keyName
	r.TargetModel = modelName
	r.TargetProtocol = protocol
	r.ReasoningEffort = r.ClientReasoningEffort
	// 每轮重置上一轮的实际出站请求与原始响应, 避免重试后残留旧渠道的信息。
	r.effectiveRequestBody = ""
	r.effectiveRequestHeaders = ""
	r.effectiveRequestURL = ""
	r.upstreamResponseBody = ""
	r.Sending = true
	r.Error = ""
	r.roundCancel = cancel
	publishRequestLocked(r)
	return r.Round
}

// normalizeReasoningEffort 统一思考等级的大小写与首尾空白, 便于界面与持久化比较。
func normalizeReasoningEffort(effort string) string {
	return strings.ToLower(strings.TrimSpace(effort))
}

// setReasoningEffort 更新本轮实际发往上游的思考等级并推送快照; 与当前值相同时不重复发布。
// 渠道 ParamOverride 改写请求体后由转发路径调用, 使实时状态与持久化日志展示生效值。
func (r *RequestState) setReasoningEffort(effort string) {
	normalized := normalizeReasoningEffort(effort)
	mu.Lock()
	defer mu.Unlock()

	if r.ReasoningEffort == normalized {
		return
	}
	r.ReasoningEffort = normalized
	publishRequestLocked(r)
}

// setEffectiveRequest 记录本轮最终发往上游的请求快照; 请求头与地址在入库前先脱敏。
func (r *RequestState) setEffectiveRequest(body []byte, headers http.Header, requestURL string) {
	bodyText := string(body)
	headerText := serializeEffectiveHeaders(headers)
	urlText := sanitizeEffectiveURL(requestURL)
	mu.Lock()
	defer mu.Unlock()

	r.effectiveRequestBody = bodyText
	r.effectiveRequestHeaders = headerText
	r.effectiveRequestURL = urlText
}

// setUpstreamResponseBody 记录本轮上游返回的原始响应体或错误正文。
func (r *RequestState) setUpstreamResponseBody(body []byte) {
	text := string(body)
	mu.Lock()
	defer mu.Unlock()

	r.upstreamResponseBody = text
}

// finishRound 记录本轮上游结果, errText 为空表示已取得可提交响应。
func (r *RequestState) finishRound(errText string) {
	mu.Lock()
	defer mu.Unlock()

	r.Sending = false
	r.Error = errText
	r.roundCancel = nil
	publishRequestLocked(r)
}

// addOutput 每个转发事件累加一个输出字符并按节流间隔发布快照; 距上次发布不足阈值时只累加不出流。
func (r *RequestState) addOutput() {
	mu.Lock()
	defer mu.Unlock()

	r.OutputChars++
	if time.Since(r.lastPublish) >= outputPublishInterval {
		r.lastPublish = time.Now()
		if !r.streamStarted.IsZero() {
			r.StreamDuration = time.Since(r.streamStarted)
		}
		publishRequestLocked(r)
	}
}

// Interrupt 中止指定请求仍在等待响应且轮次匹配的上游请求; 轮次不匹配说明该轮已结束, 不影响后续轮次。
func Interrupt(id uint64, round int) {
	mu.Lock()
	request := requests[id]
	if request == nil || request.Round != round || request.roundCancel == nil {
		mu.Unlock()
		return
	}
	cancel := request.roundCancel
	request.roundCancel = nil
	mu.Unlock()

	cancel()
}

// CancelRequest 取消指定的完整请求; 已结束请求不会被重新改写状态。
func CancelRequest(id uint64) {
	mu.Lock()
	request := requests[id]
	if request == nil {
		mu.Unlock()
		return
	}
	cancel := request.requestCancel
	request.requestCancel = nil
	mu.Unlock()

	if cancel != nil {
		cancel()
	}
}

// wait 在重新选择目标之前退避 seconds 秒; 客户端在退避期间断开时以取消终态定稿并返回 false。
func (r *RequestState) wait(ctx context.Context, seconds int) bool {
	select {
	case <-ctx.Done():
		r.markCanceled(ctx.Err(), "", nil)
		return false
	case <-time.After(time.Duration(seconds) * time.Second):
		return true
	}
}

// markCommitted 标记响应已提交, 并按响应方式记录最终正确轮次的首字或完整响应耗时。
func (r *RequestState) markCommitted(streaming bool) {
	mu.Lock()
	defer mu.Unlock()

	now := time.Now()
	r.Status = StatusCommitted
	if streaming {
		r.FirstTokenDuration = now.Sub(r.RoundStartedAt)
		r.streamStarted = now
	} else {
		r.ResponseDuration = now.Sub(r.RoundStartedAt)
	}
	publishRequestLocked(r)
}

// finishStream 记录首字节提交至流式响应实际结束的耗时。
func (r *RequestState) finishStream() {
	mu.Lock()
	defer mu.Unlock()

	if !r.streamStarted.IsZero() {
		r.StreamDuration = time.Since(r.streamStarted)
	}
}

// markSucceeded 以成功终态定稿请求。
func (r *RequestState) markSucceeded(responseBody string, usage *llm.Usage) {
	mu.Lock()

	r.Status = StatusSuccess
	r.Error = ""
	r.responseBody = responseBody
	entry := r.finishLocked(usage)
	mu.Unlock()
	// 投递给写库协程, 不阻塞转发路径, 也避免持锁期间触发持久化。
	op.RequestLogEnqueue(entry)
}

// markFailed 以失败终态定稿请求, 最终错误取自本次失败原因。
func (r *RequestState) markFailed(err error, responseBody string, usage *llm.Usage) {
	mu.Lock()

	if r.requestCtx.Err() != nil {
		r.Status = StatusCanceled
		r.Error = r.requestCtx.Err().Error()
	} else {
		r.Status = StatusFailed
		r.Error = err.Error()
	}
	if responseBody != "" {
		r.responseBody = responseBody
	}
	entry := r.finishLocked(usage)
	mu.Unlock()
	op.RequestLogEnqueue(entry)
}

// markCanceled 以取消终态定稿请求, 用于客户端提前断开或主动取消。
func (r *RequestState) markCanceled(err error, responseBody string, usage *llm.Usage) {
	mu.Lock()

	r.Status = StatusCanceled
	r.Error = err.Error()
	if responseBody != "" {
		r.responseBody = responseBody
	}
	entry := r.finishLocked(usage)
	mu.Unlock()
	op.RequestLogEnqueue(entry)
}

// finishLocked 写入用量和费用, 发布终态, 更新请求级统计并裁剪历史, 返回待持久化的日志快照; 调用方必须持有锁。
func (r *RequestState) finishLocked(usage *llm.Usage) *model.RequestLog {
	r.Sending = false
	r.roundCancel = nil
	if r.requestCancel != nil {
		r.requestCancel()
	}
	r.requestCancel = nil
	if usage != nil {
		r.Usage = *usage
	}
	metrics := usageMetrics(r.TargetModel, usage)
	r.Cost = metrics.InputCost + metrics.OutputCost
	r.Duration = time.Since(r.StartedAt)
	metrics.WaitTime = r.Duration.Milliseconds()
	if r.Status == StatusSuccess {
		metrics.RequestSuccess = 1
	} else {
		metrics.RequestFailed = 1
	}
	_ = op.StatsTotalUpdate(metrics)
	_ = op.StatsHourlyUpdate(metrics)
	_ = op.StatsDailyUpdate(context.Background(), metrics)
	if r.apiKeyID > 0 {
		_ = op.StatsAPIKeyUpdate(r.apiKeyID, metrics)
	}
	// 站点投影渠道的模型小时统计按最终轮次的实际模型记入; 非站点渠道会被 op 静默忽略。
	op.StatsSiteModelHourlyUpdate(r.ChannelID, r.TargetModel, metrics)
	// Token 监控按请求开始时间的本地日期分别归入分组与渠道凭据日聚合。
	cachedTokens, writeCachedTokens := int64(0), int64(0)
	if r.Usage.PromptTokensDetails != nil {
		cachedTokens = r.Usage.PromptTokensDetails.CachedTokens
		writeCachedTokens = r.Usage.PromptTokensDetails.WriteCachedTokens
	}
	monitorDelta := op.StatsMonitorDelta{
		InputToken:       metrics.InputToken,
		OutputToken:      metrics.OutputToken,
		CachedToken:      cachedTokens,
		WriteCachedToken: writeCachedTokens,
		InputCost:        metrics.InputCost,
		OutputCost:       metrics.OutputCost,
		WaitTime:         r.Duration.Milliseconds(),
		RequestSuccess:   metrics.RequestSuccess,
		RequestFailed:    metrics.RequestFailed,
	}
	op.StatsGroupDailyAdd(r.StartedAt, r.GroupID, r.Model, monitorDelta)
	op.StatsKeyDailyAdd(r.StartedAt, r.ChannelID, r.ChannelName, r.KeyID, r.KeyName, monitorDelta)
	entry := r.toRequestLog()
	publishRequestLocked(r)

	finished := 0
	oldest := uint64(0)
	for id, request := range requests {
		if request.Status == StatusRunning || request.Status == StatusCommitted {
			continue
		}
		finished++
		if oldest == 0 || id < oldest {
			oldest = id
		}
	}
	if finished > maxFinished {
		delete(requests, oldest)
	}
	return entry
}

// toRequestLog 把终态请求转换为持久化记录; 调用方必须持有锁。
func (r *RequestState) toRequestLog() *model.RequestLog {
	var cachedTokens, writeCachedTokens int64
	if r.Usage.PromptTokensDetails != nil {
		cachedTokens = r.Usage.PromptTokensDetails.CachedTokens
		writeCachedTokens = r.Usage.PromptTokensDetails.WriteCachedTokens
	}
	return &model.RequestLog{
		RequestID:               r.ID,
		Status:                  string(r.Status),
		StartedAt:               r.StartedAt,
		Duration:                r.Duration.Nanoseconds(),
		FirstTokenDuration:      r.FirstTokenDuration.Nanoseconds(),
		StreamDuration:          r.StreamDuration.Nanoseconds(),
		ResponseDuration:        r.ResponseDuration.Nanoseconds(),
		Model:                   r.Model,
		ClientReasoningEffort:   r.ClientReasoningEffort,
		ReasoningEffort:         r.ReasoningEffort,
		Protocol:                uint8(r.Protocol),
		GroupID:                 r.GroupID,
		APIKeyID:                r.apiKeyID,
		APIKeyName:              r.APIKeyName,
		PromptTokens:            r.Usage.PromptTokens,
		CompletionTokens:        r.Usage.CompletionTokens,
		CachedTokens:            cachedTokens,
		WriteCachedTokens:       writeCachedTokens,
		Cost:                    r.Cost,
		OutputChars:             r.OutputChars,
		Round:                   r.Round,
		ChannelID:               r.ChannelID,
		ChannelName:             r.ChannelName,
		KeyName:                 r.KeyName,
		TargetChannelKey:        r.TargetChannelKey,
		TargetModel:             r.TargetModel,
		TargetProtocol:          uint8(r.TargetProtocol),
		ClientIP:                r.ClientIP,
		ClientType:              r.ClientType,
		UserAgent:               r.UserAgent,
		Error:                   r.Error,
		RequestBody:             model.TextBody(r.requestBody),
		ResponseBody:            model.TextBody(r.responseBody),
		EffectiveRequestBody:    model.TextBody(r.effectiveRequestBody),
		EffectiveRequestHeaders: model.TextBody(r.effectiveRequestHeaders),
		EffectiveRequestURL:     r.effectiveRequestURL,
		UpstreamResponseBody:    model.TextBody(r.upstreamResponseBody),
	}
}

// usageMetrics 将统一用量按模型单价转换为 Token 与费用统计; 无用量或价格时对应费用为零。
func usageMetrics(modelName string, usage *llm.Usage) model.StatsMetrics {
	if usage == nil {
		return model.StatsMetrics{}
	}
	metrics := model.StatsMetrics{InputToken: usage.PromptTokens, OutputToken: usage.CompletionTokens}
	modelPrice, err := op.LLMGet(modelName)
	if err != nil || (modelPrice.Input == 0 && modelPrice.Output == 0 && modelPrice.CacheRead == 0 && modelPrice.CacheWrite == 0) {
		if fallback := price.GetLLMPrice(modelName); fallback != nil {
			modelPrice = *fallback
		} else if err != nil {
			return metrics
		}
	}
	cachedTokens, writeCachedTokens := int64(0), int64(0)
	if usage.PromptTokensDetails != nil {
		cachedTokens = usage.PromptTokensDetails.CachedTokens
		writeCachedTokens = usage.PromptTokensDetails.WriteCachedTokens
	}
	inputTokens := max(int64(0), usage.PromptTokens-cachedTokens-writeCachedTokens)
	metrics.InputCost = (float64(inputTokens)*modelPrice.Input + float64(cachedTokens)*modelPrice.CacheRead + float64(writeCachedTokens)*modelPrice.CacheWrite) / 1_000_000
	metrics.OutputCost = float64(usage.CompletionTokens) * modelPrice.Output / 1_000_000
	return metrics
}

// publishRequestLocked 非阻塞发布最新请求状态, 连接拥塞时关闭它并交给客户端重连获取全量快照; 调用方必须持有锁。
func publishRequestLocked(request *RequestState) {
	for stream := range watchers {
		select {
		case stream <- *request:
		default:
			delete(watchers, stream)
			close(stream)
		}
	}
}

// OpenRequestStream 注册请求状态流连接, 返回按请求 ID 倒序的全部快照和后续增量通道。
// 日志页不提供排序开关, 而 requests 是 map, 遍历顺序随机, 故顺序须由此处定稿。
func OpenRequestStream() ([]RequestState, chan RequestState) {
	mu.Lock()
	defer mu.Unlock()

	stream := make(chan RequestState, streamBuffer)
	watchers[stream] = struct{}{}

	snapshot := make([]RequestState, 0, len(requests))
	for _, request := range requests {
		snapshot = append(snapshot, *request)
	}
	sort.Slice(snapshot, func(i, j int) bool { return snapshot[i].ID > snapshot[j].ID })
	return snapshot, stream
}

// CloseRequestStream 注销并关闭指定请求状态流连接。
func CloseRequestStream(stream chan RequestState) {
	mu.Lock()
	defer mu.Unlock()

	if _, exists := watchers[stream]; exists {
		delete(watchers, stream)
		close(stream)
	}
}

// RequestBody 返回指定请求保存的原始请求体; 记录已被裁剪时回落到持久化日志, 使历史卡片仍能展开详情。
func RequestBody(id uint64) string {
	mu.Lock()
	request := requests[id]
	var body string
	if request != nil {
		body = request.requestBody
	}
	mu.Unlock()
	if request != nil {
		return body
	}
	requestBody, _ := op.RequestLogBodies(context.Background(), id)
	return requestBody
}

// ResponseBody 返回指定请求当前保存的响应体; 记录已被裁剪时回落到持久化日志, 响应未完成时返回空串。
func ResponseBody(id uint64) string {
	mu.Lock()
	request := requests[id]
	var body string
	if request != nil {
		body = request.responseBody
	}
	mu.Unlock()
	if request != nil {
		return body
	}
	_, responseBody := op.RequestLogBodies(context.Background(), id)
	return responseBody
}

// Clear 删除全部已结束的请求记录并清空协议兼容学习缓存。
func Clear() {
	resetAllProtocolCompat()
	mu.Lock()
	defer mu.Unlock()

	for id, request := range requests {
		if request.Status != StatusRunning && request.Status != StatusCommitted {
			delete(requests, id)
		}
	}
}

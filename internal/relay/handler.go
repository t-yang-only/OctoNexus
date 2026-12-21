package relay

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/bestruirui/octopus/internal/model"
	"github.com/bestruirui/octopus/internal/op"
	"github.com/gin-contrib/sse"
	"github.com/gin-gonic/gin"
	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/transformer"
	"github.com/looplj/axonhub/llm/transformer/anthropic"
	"github.com/looplj/axonhub/llm/transformer/openai"
	"github.com/looplj/axonhub/llm/transformer/openai/responses"
	"github.com/tidwall/sjson"
)

// Forward 按客户端协议承载一个请求的完整转发过程: 解析请求, 定位分组, 循环选目标请求上游, 直至提交响应或请求结束。
func Forward(format llm.APIFormat) gin.HandlerFunc {
	// 客户端协议同时定出入站转换器和请求协议位: 后者随请求状态推给界面, 也是每轮选择上游协议的首选。
	var inbound transformer.Inbound
	requestProtocol := model.ProtocolOpenAIChatCompletion
	switch format {
	case llm.APIFormatOpenAIResponse:
		inbound = responses.NewInboundTransformer()
		requestProtocol = model.ProtocolOpenAIResponse
	case llm.APIFormatAnthropicMessage:
		inbound = anthropic.NewInboundTransformer()
		requestProtocol = model.ProtocolAnthropicMessage
	default:
		inbound = openai.NewInboundTransformer()
	}

	return func(c *gin.Context) {
		// WS 入站在提交前遇到上游失败时尽快把错误交还客户端, 不按 HTTP 的重试间隔无限等待。
		wsFailFast := c.GetBool(wsFailFastContextKey)
		// 完整读取客户端请求, 正文先登记到请求状态, 后续每轮直接改写为当前目标请求。
		raw, err := httpclient.ReadHTTPRequest(c.Request)
		if err != nil {
			rejectRequest(c, inbound, err)
			return
		}

		// 此处只读取选组和分流所需字段; 完整协议校验由同协议上游或跨协议 pipeline 完成。
		var metadata struct {
			Model     string `json:"model"`  // 客户端请求的分组名称。
			Streaming bool   `json:"stream"` // 客户端是否请求流式响应。
		}
		if err := json.Unmarshal(raw.Body, &metadata); err != nil {
			rejectRequest(c, inbound, err)
			return
		}

		// API Key 限定了模型范围时只放行范围内的模型, 为空表示不限制。
		if allowed, ok := c.Get("supported_models"); ok {
			if names, _ := allowed.([]string); len(names) > 0 && !slices.Contains(names, metadata.Model) {
				rejectRequest(c, inbound, errors.New("model not supported by this api key"))
				return
			}
		}

		// 客户端请求的模型名称即分组名称; 分组不存在说明模型名错误, 等待也不会出现该分组。
		// 分组主键随请求状态一并登记, 界面由此可直接按主键取分组而不必按名称回查。
		group, err := op.GroupGetByNameForRelay(metadata.Model)
		if err != nil {
			rejectRequest(c, inbound, errors.New("model not found"))
			return
		}

		// 登记进程内请求状态, 返回的记录是后续全部状态写入和前端可视化推送的入口。
		// 入站转换器统一解析各协议的思考等级; 解析失败仍由原有转发流程处理请求。
		reasoningEffort := ""
		if parsed, parseErr := inbound.TransformRequest(c.Request.Context(), raw); parseErr == nil {
			reasoningEffort = parsed.ReasoningEffort
		}
		request := newRequestState(c.Request.Context(), metadata.Model, reasoningEffort, group.ID, requestProtocol, string(raw.Body), c.GetInt("api_key_id"), extractClientInfo(c))
		ctx := request.requestCtx
		// 当前轮次预占的凭据并发槽; 退出与 panic 时兜底归还, 正常路径在换目标或重试前显式归还。
		var heldSlot *keyConcurrencySlot
		defer func() {
			heldSlot.Release()
		}()
		// Responses 请求携带已知 previous_response_id 时用本地存档重建完整请求体并移除续传字段,
		// 使无状态上游与渠道/传输故障转移都能直接接续对话; 未知 ID 保持原样透传。
		replayPlan := responsesReplayPlan{}
		if format == llm.APIFormatOpenAIResponse {
			replayPlan = prepareResponsesReplayPlan(c.GetInt("api_key_id"), group.ID, metadata.Model, raw.Body)
			if replayPlan.Replayed {
				raw.Body = replayPlan.Body
			}
		}
		// 渠道参数覆盖与自定义 Header 在构造出站请求时应用, 届时把最终出站请求快照同步到请求状态;
		// 同时从实际出站正文提取生效的思考等级。
		onOutboundRequest := func(outboundRequest *httpclient.Request) {
			body := outboundRequest.Body
			if len(body) == 0 {
				body = outboundRequest.JSONBody
			}
			if effort := extractEffectiveReasoningEffort(body); effort != "" {
				request.setReasoningEffort(effort)
			}
			request.setEffectiveRequest(body, outboundRequest.Headers, effectiveRequestURL(outboundRequest))
		}
		failuresByItem := make(map[int]int) // 各成员在本请求内的失败次数; 负载均衡下成员交错尝试也能累计到各自上限。
		totalAttempts := 0                  // 本请求已消耗的上游尝试与失败轮次总数。
		lastErr := error(nil)               // 最近一次失败原因, 用于达到总尝试上限后回给客户端。
		var roundRequestBody []byte         // 本轮实际发出(已完成模型改写)的客户端协议请求体, 成功后用于写入会话存档。

		for {
			if ctx.Err() != nil {
				request.markCanceled(ctx.Err(), "", nil)
				return
			}

			// 分组配置和成员随时可改, 故每轮重新读取; 分组被删除时等待它重新出现。
			group, err = op.GroupGetByNameForRelay(metadata.Model)
			if err != nil {
				loopPolicy := model.DefaultGroupRelayConfig()
				totalAttempts++
				lastErr = err
				if totalAttempts >= loopPolicy.MaxTotalAttempts {
					failForwardRequest(c, inbound, request, ctx, format, upstreamFailureStatus(lastErr), lastErr)
					return
				}
				if !request.wait(ctx, loopPolicy.MemberRetryIntervalSeconds) {
					return
				}
				continue
			}
			// 尚未确定成员与渠道时, 循环上限与等待间隔按分组当前策略解析(继承模式取全局默认)。
			loopPolicy := op.ResolveRoutePolicy(&group, nil)

			// 先解析成员凭据并发配置并取得唤醒通道快照: 快照早于预占尝试,
			// 选中失败后等待它, 槽在尝试与等待之间释放也不会丢失唤醒。
			capacityTargets := resolveKeyCapacityTargets(group.Items)
			notify := keyConcurrency.NotifyChan()

			// 手动模式优先人工指定的成员, 其凭据并发已满时按优先级顺位溢出到其余成员;
			// 故障转移模式按优先级选择未禁用且不在冷却中的成员, 并发已满的成员跳过且不冷却;
			// 负载均衡模式在可用成员间轮询并跳过饱和成员; 无可用成员时等待重新选择。
			// 没有目标时等待重新选择, 期间人工切换渠道, 补齐成员或成员冷却到期即可让请求继续。
			var item model.GroupItem
			var capacityBlocked bool
			item, heldSlot, capacityBlocked = pickGroupItemWithCapacity(group, capacityTargets, nil)
			if item.ID == 0 {
				// 成员本身可选但凭据并发全满: 等待任意槽释放后重新按分组顺位选路,
				// 不消耗总尝试次数, 也不写入冷却或按失败退避等待。
				if capacityBlocked {
					if err := keyConcurrency.WaitChan(ctx, notify); err != nil {
						request.markCanceled(ctx.Err(), "", nil)
						return
					}
					continue
				}
				if wsFailFast {
					if lastErr == nil {
						lastErr = errors.New("no available channel")
					}
					request.markFailed(lastErr, "", nil)
					rejectWSUpstreamError(c, inbound, lastErr)
					return
				}
				totalAttempts++
				if lastErr == nil {
					lastErr = errors.New("no available channel for request")
				}
				if totalAttempts >= loopPolicy.MaxTotalAttempts {
					failForwardRequest(c, inbound, request, ctx, format, upstreamFailureStatus(lastErr), lastErr)
					return
				}
				if !request.wait(ctx, loopPolicy.MemberRetryIntervalSeconds) {
					return
				}
				continue
			}

			// 成员指向的授权缺失, 凭据被停用或两侧已被删除时等待, 该成员可能很快被改回可用配置。
			// ChannelGrantGet 一次校验齐这几种情况, 取到的授权必然可直接转发, 无需再逐项检查。
			grant, err := op.ChannelGrantGet(item.ChannelGrantID)
			if err != nil {
				releaseRouteProbe(group, item.ID)
				heldSlot.Release()
				heldSlot = nil
				if wsFailFast {
					request.markFailed(err, "", nil)
					rejectWSUpstreamError(c, inbound, err)
					return
				}
				totalAttempts++
				lastErr = err
				if totalAttempts >= loopPolicy.MaxTotalAttempts {
					failForwardRequest(c, inbound, request, ctx, format, upstreamFailureStatus(lastErr), lastErr)
					return
				}
				if !request.wait(ctx, loopPolicy.MemberRetryIntervalSeconds) {
					return
				}
				continue
			}
			channelModel := grant.ChannelModel
			channelKey := grant.ChannelKey

			// 成员指向的渠道已被删除时同样等待, 该成员可能很快被改回可用渠道。
			channel, err := op.ChannelGet(channelModel.ChannelID)
			if err != nil {
				releaseRouteProbe(group, item.ID)
				heldSlot.Release()
				heldSlot = nil
				if wsFailFast {
					request.markFailed(err, "", nil)
					rejectWSUpstreamError(c, inbound, err)
					return
				}
				totalAttempts++
				lastErr = err
				if totalAttempts >= loopPolicy.MaxTotalAttempts {
					failForwardRequest(c, inbound, request, ctx, format, upstreamFailureStatus(lastErr), lastErr)
					return
				}
				if !request.wait(ctx, loopPolicy.MemberRetryIntervalSeconds) {
					return
				}
				continue
			}
			// 命中渠道后按分组策略来源解析本次实际生效的 Relay 配置。
			policy := op.ResolveRoutePolicy(&group, &channel)

			// 渠道在选路间隙进入定时关闭窗口时立即让位给下一成员, 不对不可用渠道发起上游请求。
			if !channel.IsAvailableAt(time.Now()) {
				releaseRouteProbe(group, item.ID)
				recordRouteFailure(group, item.ID, policy.MemberMaxAttempts, policy)
				heldSlot.Release()
				heldSlot = nil
				continue
			}
			// 将分组成员配置的真实模型写入本轮上游请求。
			raw.Body, err = sjson.SetBytes(raw.Body, "model", channelModel.Name)
			if err != nil {
				request.markFailed(err, "", nil)
				rejectRequest(c, inbound, err)
				return
			}
			// OpenAI Chat 流式响应需显式要求上游在末尾附带用量。
			if metadata.Streaming && format == llm.APIFormatOpenAIChatCompletion {
				raw.Body, err = sjson.SetBytes(raw.Body, "stream_options.include_usage", true)
				if err != nil {
					request.markFailed(err, "", nil)
					rejectRequest(c, inbound, err)
					return
				}
			}
			roundRequestBody = slices.Clone(raw.Body)

			// 按授权声明与自动兜底顺序构造本轮可尝试的协议候选: 首选 want 透传, 其次已声明协议转换,
			// 最后未被声明的其余主流协议自动兜底。候选按顺序尝试, 成功即提交, 协议/端点不兼容时换下一候选。
			candidates, candidateErr := buildOutboundCandidates(channel, grant, *channelKey, requestProtocol)

			var (
				result         *upstreamResponse // 最终成功候选取得的可提交响应。
				selectedPass   bool              // 最终成功候选是否为同协议透传。
				roundCtx       context.Context   // 最近一个候选尝试的独立取消上下文。
				cancelRound    context.CancelFunc
				roundStartedAt time.Time // 最近一个候选尝试的开始时间。
				capture        *upstreamCapture
			)
			interrupted := false
			err = nil
			if candidateErr != nil {
				// 无法构造候选协议时与原有构造出站请求失败一致: 登记协议 0 并消耗一次总尝试预算。
				var cancelRoundCause context.CancelCauseFunc
				roundCtx, cancelRoundCause = context.WithCancelCause(ctx)
				cancelRound = func() { cancelRoundCause(context.Canceled) }
				request.startRound(cancelRound, channel.ID, channel.Name, channelKey.Name, channelModel.Name, 0, channelKey.ID)
				totalAttempts++
				roundStartedAt = time.Now()
				capture = newUpstreamCapture()
				err = candidateErr
			} else {
				for candidateIndex := range candidates {
					candidate := candidates[candidateIndex]
					// 每个候选尝试建立独立取消入口并登记当前目标协议; 最终一次尝试的目标协议保留在请求状态中。
					var cancelRoundCause context.CancelCauseFunc
					roundCtx, cancelRoundCause = context.WithCancelCause(ctx)
					cancelRound = func() { cancelRoundCause(context.Canceled) }
					request.startRound(cancelRound, channel.ID, channel.Name, channelKey.Name, channelModel.Name, candidate.protocol, channelKey.ID)
					// 每次候选尝试(含构造出站请求失败)都消耗一次总尝试预算。
					totalAttempts++
					roundStartedAt = time.Now()
					capture = newUpstreamCapture()

					timeoutSeconds := policy.MemberNonStreamResponseTimeoutSeconds   // 非流式等待完整响应, 流式分支限制首个可提交响应的等待时间。
					timeoutErr := errors.New("upstream non-stream response timeout") // 具体错误用于区分超时与人工中止。
					if metadata.Streaming {
						timeoutSeconds = policy.MemberStreamFirstEventTimeoutSeconds
						timeoutErr = errors.New("upstream stream first event timeout")
					}
					// 计时器取消当前候选上下文, 让等待 HTTP 响应或暂存启动事件的调用及时返回。
					timeoutTimer := time.AfterFunc(time.Duration(timeoutSeconds)*time.Second, func() {
						cancelRoundCause(timeoutErr)
					})
					var attemptResult *upstreamResponse
					var attemptErr error
					// 客户端与渠道协议一致时直接透传, 其余组合通过 pipeline 转换并保留视频内容。
					if candidate.passthrough {
						attemptResult, attemptErr = sendPassthrough(roundCtx, format, raw, channel, channelKey, candidate.outbound, metadata.Streaming, channelModel.Name, onOutboundRequest, capture)
					} else {
						attemptResult, attemptErr = sendConverted(roundCtx, format, raw, channel, channelKey, candidate.outbound, metadata.Streaming, onOutboundRequest, capture)
					}
					// 上游调用返回即结束首响应等待; Stop 失败说明已到期, 主动取消可避免等待异步回调完成。
					if !timeoutTimer.Stop() {
						cancelRoundCause(timeoutErr)
					}
					if context.Cause(roundCtx) == timeoutErr {
						attemptErr = timeoutErr
						// 超时与响应返回同时发生时舍弃尚未提交的流结果, 避免把超时误记为成功。
						if attemptResult != nil && attemptResult.events != nil {
							attemptResult.events.Close()
							if attemptResult.closeIdle != nil {
								attemptResult.closeIdle()
							}
						}
						attemptResult = nil
					}

					if attemptErr == nil {
						recordProtocolWorking(channel.ID, channelModel.Name, candidate.protocol)
						result = attemptResult
						selectedPass = candidate.passthrough
						err = nil
						break
					}

					// 记录本次候选尝试失败时的上游原始错误正文; 后续候选或最终失败会覆盖它。
					request.setUpstreamResponseBody(capture.Bytes())
					request.finishRound(attemptErr.Error())
					lastErr = attemptErr

					// 父上下文结束说明客户端已经取消, 归还探测占用并以取消终态结束请求。
					if ctx.Err() != nil {
						releaseRouteProbe(group, item.ID)
						request.markCanceled(ctx.Err(), "", nil)
						return
					}
					// 仅人工中止本轮时不计失败也不等待; 交由外层重新选路。
					if context.Cause(roundCtx) == context.Canceled {
						releaseRouteProbe(group, item.ID)
						interrupted = true
						break
					}

					// 入站视频内容本身 malformed 属于客户端请求错误: 直接以 400 返回清晰原因, 不重试候选或成员。
					var inputVideoErr *videoInputError
					if errors.As(attemptErr, &inputVideoErr) {
						cancelRound()
						request.markFailed(attemptErr, "", nil)
						rejectRequestStatus(c, inbound, http.StatusBadRequest, attemptErr)
						return
					}
					// 目标协议无法编码或恢复视频内容: 属于内容转换失败, 直接以 400 返回清晰原因, 不静默丢弃或继续兜底。
					var restoreVideoErr *videoRestoreError
					if errors.As(attemptErr, &restoreVideoErr) {
						cancelRound()
						request.markFailed(attemptErr, "", nil)
						rejectRequestStatus(c, inbound, http.StatusBadRequest, attemptErr)
						return
					}
					// 提交前明确的协议/端点不兼容(含跨 Anthropic/OpenAI 鉴权体系 401/403)且仍有后续候选与预算时,
					// 在同一成员上换下一协议继续, 并记录不兼容协议以免后续请求重复踩坑, 不计入成员失败也不写冷却。
					if candidateIndex+1 < len(candidates) &&
						totalAttempts < policy.MaxTotalAttempts &&
						shouldFallbackProtocolCandidate(candidate.protocol, candidates[candidateIndex+1].protocol, grant.Protocols, attemptErr) {
						recordProtocolIncompatible(channel.ID, channelModel.Name, candidate.protocol)
						cancelRound()
						continue
					}

					// 非协议失败或候选已耗尽: 结束候选循环, 交由既有成员失败/冷却逻辑处理。
					err = attemptErr
					break
				}
			}
			if interrupted {
				releaseRouteProbe(group, item.ID)
				heldSlot.Release()
				heldSlot = nil
				continue
			}
			if err == nil && result == nil {
				err = errors.New("upstream request failed")
			}
			passthrough := selectedPass

			if err != nil {
				err = normalizePreviousResponseError(err)
				// 记录本轮上游调用返回的原始错误正文, 失败重试后仍保留最后一次尝试的内容。
				if capture != nil {
					request.setUpstreamResponseBody(capture.Bytes())
				}
				lastErr = err
				// 记录本轮上游调用已经结束及其失败原因。
				request.finishRound(err.Error())
				// 父上下文结束说明客户端已经取消, 归还探测占用并以取消终态结束请求。
				if ctx.Err() != nil {
					releaseRouteProbe(group, item.ID)
					heldSlot.Release()
					heldSlot = nil
					request.markCanceled(ctx.Err(), "", nil)
					return
				}
				// 仅人工中止本轮时不计失败也不等待; 响应超时属于真实失败并消耗尝试次数。
				if context.Cause(roundCtx) == context.Canceled {
					releaseRouteProbe(group, item.ID)
					heldSlot.Release()
					heldSlot = nil
					continue
				}
				cancelRound()
				// 本轮真实失败只计入当前渠道和成员, 客户端取消与人工中止不计为渠道故障。
				metrics := model.StatsMetrics{WaitTime: time.Since(roundStartedAt).Milliseconds(), RequestFailed: 1}
				_ = op.ChannelStatsUpdate(channel.ID, metrics)
				_ = op.ChannelModelStatsUpdate(channelModel.ID, metrics)
				_ = op.ChannelKeyStatsUpdate(channelKey.ID, metrics)

				// 按成员累计本请求内的失败次数, 达到成员尝试上限时冷却并立即重新选路, 否则等待后重试。
				failuresByItem[item.ID]++
				lastErr = err
				cooled := recordRouteFailure(group, item.ID, failuresByItem[item.ID], policy)
				// 冷却结论先落定再归还并发槽, 避免等待者抢在失败成员进入冷却前重新选中它。
				heldSlot.Release()
				heldSlot = nil
				// 达到整次请求的总尝试上限后立即停止重试与等待, 以客户端协议错误格式返回。
				if totalAttempts >= policy.MaxTotalAttempts {
					failForwardRequest(c, inbound, request, ctx, format, upstreamFailureStatus(lastErr), lastErr)
					return
				}
				if wsFailFast {
					// 故障转移分组先快速尝试重试/下一成员, 全部不可用时由 item.ID==0 出口报错;
					// 手动分组没有可切换成员, 首次失败即结束。
					if group.Mode != model.GroupModeManual {
						continue
					}
					request.markFailed(err, "", nil)
					rejectWSUpstreamError(c, inbound, err)
					return
				}
				if cooled {
					continue
				}
				if !request.wait(ctx, policy.MemberRetryIntervalSeconds) {
					return
				}
				continue
			}
			// 记录本轮已经取得可提交的上游响应。
			request.finishRound("")
			// 请求级取消可能与上游成功同时到达, 此时不应提交响应或继续重试。
			if ctx.Err() != nil {
				releaseRouteProbe(group, item.ID)
				heldSlot.Release()
				heldSlot = nil
				if result != nil {
					if passthrough && result.first != nil {
						capture.AppendEvent(result.first)
					}
					request.setUpstreamResponseBody(capture.Bytes())
				}
				request.markCanceled(ctx.Err(), "", result.usage)
				return
			}
			roundWaitTime := time.Since(roundStartedAt).Milliseconds() // 流式响应统计到启动事件可以提交为止。
			// 上游成功后解除该成员的冷却与探测占用, 并按路由配置开始亲和。
			recordRouteSuccess(group, item.ID, policy)
			// 同协议透传时原样返回上游响应头; 跨协议响应没有需要透传的响应头。
			for key, values := range result.header {
				c.Writer.Header()[key] = values
			}

			// 非流式响应已经完整取得, 提交后一次写给客户端。
			if !metadata.Streaming {
				cancelRound()
				heldSlot.Release()
				heldSlot = nil
				request.setUpstreamResponseBody(capture.Bytes())
				if c.Writer.Header().Get("Content-Type") == "" {
					c.Header("Content-Type", "application/json")
				}
				// 非流式响应已有完整用量, 本轮渠道和成员统计可在提交前一次完成。
				metrics := usageMetrics(channelModel.Name, result.usage)
				metrics.WaitTime = roundWaitTime
				metrics.RequestSuccess = 1
				_ = op.ChannelStatsUpdate(channel.ID, metrics)
				_ = op.ChannelModelStatsUpdate(channelModel.ID, metrics)
				_ = op.ChannelKeyStatsUpdate(channelKey.ID, metrics)
				if replayPlan.CanStore {
					responseID, outputItems := parseResponsesReplayResponseBody(result.body)
					if responseID != "" {
						storeResponsesReplayTurn(replayPlan, c.GetInt("api_key_id"), group.ID, metadata.Model, roundRequestBody, responseID, outputItems)
					}
				}
				request.markCommitted(false)
				n, err := c.Writer.Write(result.body)
				if err == nil && n != len(result.body) {
					err = io.ErrShortWrite
				}
				if err != nil {
					if ctx.Err() != nil {
						request.markCanceled(ctx.Err(), string(result.body), result.usage)
					} else {
						request.markFailed(err, string(result.body), result.usage)
					}
					return
				}
				request.markSucceeded(string(result.body), result.usage)
				return
			}

			// 首帧提交后仍需逐个事件判断协议终态: 上游发出结束事件后未必立即关闭响应体, 继续读取会一直阻塞到
			// 客户端断开, 从而把已完整交付的响应误判为 context canceled。
			if c.Writer.Header().Get("Content-Type") == "" {
				c.Header("Content-Type", "text/event-stream")
			}
			var encoded bytes.Buffer
			var chunks []*httpclient.StreamEvent
			collector := &responsesOutputCollector{}
			replayStored := false
			// 同协议透传的客户端事件即上游原始事件, 由转发循环按原始帧累积; 跨协议由中间件在读取原始流时累积。
			capturePassthroughEvents := passthrough
			event := result.first
			last := result.last // 已转发的最后一个事件是否已按客户端协议结束整个响应流。
			committed := false
			for {
				if event != nil {
					chunks = append(chunks, event)
					collector.observe(event.Data)
					// 终态事件写回客户端前先落存档, 保证客户端立即发起下一轮续传时一定能命中本地历史。
					if last && err == nil && replayPlan.CanStore && !replayStored {
						responseID := collector.responseIDValue()
						outputItems := collector.outputItems()
						if responseID != "" {
							storeResponsesReplayTurn(replayPlan, c.GetInt("api_key_id"), group.ID, metadata.Model, roundRequestBody, responseID, outputItems)
							replayStored = true
						}
					}
					if capturePassthroughEvents {
						capture.AppendEvent(event)
					}
					// 每个事件计一个输出字符供日志页展示, 按节流间隔发布。
					request.addOutput()
					encoded.Reset()
					if encodeErr := sse.Encode(&encoded, sse.Event{Id: event.LastEventID, Event: event.Type, Data: event.Data}); encodeErr != nil {
						err = encodeErr
						break
					}
					if !committed {
						request.markCommitted(true)
						committed = true
					}
					n, writeErr := c.Writer.Write(encoded.Bytes())
					if writeErr == nil && n != encoded.Len() {
						writeErr = io.ErrShortWrite
					}
					if writeErr != nil {
						err = writeErr
						break
					}
					c.Writer.Flush()
				}
				if last {
					break
				}
				if !result.events.Next() {
					err = result.events.Err()
					break
				}
				event = result.events.Current()
				// 已提交的响应不能再换目标重试, 结束事件自身携带的失败原样转发给客户端, 并在转发后作为本请求终态。
				last, err = inspectStreamEvent(format, event)
			}
			request.finishStream()
			result.events.Close()
			// 事件流已读完, 渠道专用代理的独占连接池到此归还。
			if result.closeIdle != nil {
				result.closeIdle()
			}
			cancelRound()
			// 流式上游事件已全部读完, 在聚合与统计前归还凭据并发槽。
			heldSlot.Release()
			heldSlot = nil
			// 使用客户端协议转换器聚合已转发事件, 统一取得最终响应正文和用量。
			responseBody, meta, aggregateErr := inbound.AggregateStreamChunks(context.WithoutCancel(ctx), chunks)
			if aggregateErr == nil {
				result.usage = meta.Usage
			}
			// 流式响应结束并聚合出用量后, 按最终结果完成本轮渠道和成员统计。
			metrics := usageMetrics(channelModel.Name, result.usage)
			metrics.WaitTime = roundWaitTime
			if err == nil {
				metrics.RequestSuccess = 1
			} else {
				metrics.RequestFailed = 1
			}
			_ = op.ChannelStatsUpdate(channel.ID, metrics)
			_ = op.ChannelModelStatsUpdate(channelModel.ID, metrics)
			_ = op.ChannelKeyStatsUpdate(channelKey.ID, metrics)
			request.setUpstreamResponseBody(capture.Bytes())
			if err != nil {
				if ctx.Err() != nil {
					request.markCanceled(ctx.Err(), string(responseBody), result.usage)
				} else {
					request.markFailed(err, string(responseBody), result.usage)
				}
				return
			}
			if replayPlan.CanStore && !replayStored {
				responseID := collector.responseIDValue()
				outputItems := collector.outputItems()
				if responseID == "" {
					bodyID, bodyOutput := parseResponsesReplayResponseBody(responseBody)
					responseID = bodyID
					if len(outputItems) == 0 {
						outputItems = bodyOutput
					}
				}
				if responseID != "" {
					storeResponsesReplayTurn(replayPlan, c.GetInt("api_key_id"), group.ID, metadata.Model, roundRequestBody, responseID, outputItems)
				}
			}
			request.markSucceeded(string(responseBody), result.usage)
			return
		}
	}
}

// rejectRequest 以客户端协议的错误格式返回请求级失败, 用于尚未登记状态因而无需定稿的请求。
func rejectRequest(c *gin.Context, inbound transformer.Inbound, err error) {
	rejectRequestStatus(c, inbound, http.StatusBadRequest, err)
}

// rejectRequestStatus 以客户端协议的错误格式返回指定状态码的请求级失败。
func rejectRequestStatus(c *gin.Context, inbound transformer.Inbound, status int, err error) {
	detailType := "invalid_request_error"
	if status >= http.StatusInternalServerError {
		detailType = "server_error"
	}
	response := inbound.TransformError(c.Request.Context(), &llm.ResponseError{
		StatusCode: status,
		Detail:     llm.ErrorDetail{Message: err.Error(), Type: detailType},
	})
	c.Data(response.StatusCode, "application/json", response.Body)
	c.Abort()
}

// upstreamFailureStatus 按最近一次失败原因选择返回给客户端的状态码: 无可用目标 503, 超时 504, 其余上游失败 502。
func upstreamFailureStatus(err error) int {
	if err == nil {
		return http.StatusServiceUnavailable
	}
	var responseErr *llm.ResponseError
	if errors.As(err, &responseErr) && responseErr != nil && responseErr.StatusCode >= http.StatusBadRequest &&
		responseErr.Detail.Code == "previous_response_not_found" {
		return responseErr.StatusCode
	}
	message := strings.ToLower(err.Error())
	if errors.Is(err, context.DeadlineExceeded) || strings.Contains(message, "timeout") {
		return http.StatusGatewayTimeout
	}
	if strings.Contains(message, "no available channel") || strings.Contains(message, "not found") {
		return http.StatusServiceUnavailable
	}
	return http.StatusBadGateway
}

// failForwardRequest 以失败终态定稿请求并按客户端入站协议格式写出上游错误响应。
func failForwardRequest(c *gin.Context, inbound transformer.Inbound, request *RequestState, ctx context.Context, format llm.APIFormat, status int, err error) {
	if ctx.Err() != nil {
		request.markCanceled(ctx.Err(), "", nil)
		return
	}
	if err == nil {
		err = errors.New("upstream request failed")
	}
	err = normalizePreviousResponseError(err)
	request.markFailed(err, "", nil)
	errorType := "upstream_error"
	if format == llm.APIFormatAnthropicMessage {
		// Anthropic 错误信封顶层 type 固定为 error, 由入站转换器原样带入。
		errorType = "error"
	}
	detail := llm.ErrorDetail{Message: err.Error(), Type: errorType}
	var responseErr *llm.ResponseError
	if errors.As(err, &responseErr) && responseErr != nil && responseErr.Detail.Code == "previous_response_not_found" {
		if responseErr.StatusCode >= http.StatusBadRequest {
			status = responseErr.StatusCode
		}
		detail = responseErr.Detail
		if detail.Message == "" {
			detail.Message = err.Error()
		}
	}
	response := inbound.TransformError(c.Request.Context(), &llm.ResponseError{
		StatusCode: status,
		Detail:     detail,
	})
	c.Data(response.StatusCode, "application/json", response.Body)
	c.Abort()
}

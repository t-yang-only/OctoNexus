package relay

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"strings"
	"time"

	"github.com/bestruirui/octopus/internal/model"
	"github.com/bestruirui/octopus/internal/op"
	"github.com/bestruirui/octopus/internal/relay/bodycache"
	"github.com/gin-gonic/gin"
	"github.com/looplj/axonhub/llm"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

const (
	// imageGenerationMaxBytes 是 JSON 生成请求的正文上限; 超过按 413 拒绝, 避免把超大正文读进内存。
	imageGenerationMaxBytes int64 = 32 << 20
	// imageUpstreamErrorBodyLimit 是读取上游错误响应正文的上限, 只用于错误信息与日志。
	imageUpstreamErrorBodyLimit int64 = 16 << 10
	// imageCopyBufferSize 是图片响应流式转发的缓冲区大小。
	imageCopyBufferSize = 32 << 10
	// imageUsageMaxCollectSize 是扫描 usage 子对象时的最大收集字节数。
	imageUsageMaxCollectSize = 64 << 10
)

// imageHopByHopHeaders 是按 RFC 7230 不应透传的逐跳响应头(小写); 另含 Content-Length,
// 响应正文由本层流式复制, 长度以实际写出为准, 避免分块或改写导致长度不一致。
var imageHopByHopHeaders = map[string]bool{
	"connection":          true,
	"keep-alive":          true,
	"proxy-authenticate":  true,
	"proxy-authorization": true,
	"te":                  true,
	"trailer":             true,
	"transfer-encoding":   true,
	"upgrade":             true,
	"content-length":      true,
}

// imageRequestSkipHeaders 是不从客户端透传到上游的请求头(小写): 逐跳头, 库自管头与客户端鉴权头。
var imageRequestSkipHeaders = map[string]bool{
	"connection":          true,
	"keep-alive":          true,
	"proxy-authenticate":  true,
	"proxy-authorization": true,
	"proxy-connection":    true,
	"te":                  true,
	"trailer":             true,
	"transfer-encoding":   true,
	"upgrade":             true,
	"content-length":      true,
	"content-type":        true,
	"accept":              true,
	"accept-encoding":     true,
	"host":                true,
	"authorization":       true,
	"x-api-key":           true,
	"api-key":             true,
	"cookie":              true,
}

// imageAPIError 是图片接口以 OpenAI 风格错误信封返回的请求级失败。
type imageAPIError struct {
	status  int
	code    string
	message string
}

func (e *imageAPIError) Error() string { return e.message }

func newImageBadRequest(message string) *imageAPIError {
	return &imageAPIError{status: http.StatusBadRequest, code: "invalid_request_error", message: message}
}

// imageErrorType 按状态码给出 OpenAI 错误信封中的 type 字段。
func imageErrorType(status int) string {
	switch {
	case status == http.StatusBadRequest:
		return "invalid_request_error"
	case status == http.StatusNotFound:
		return "invalid_request_error"
	case status == http.StatusRequestEntityTooLarge:
		return "invalid_request_error"
	case status == http.StatusServiceUnavailable:
		return "service_unavailable_error"
	default:
		return "upstream_error"
	}
}

// writeImageAPIError 把图片请求级错误写成 OpenAI 风格的 JSON 错误响应。
func writeImageAPIError(c *gin.Context, apiErr *imageAPIError) {
	c.AbortWithStatusJSON(apiErr.status, gin.H{
		"error": gin.H{
			"message": apiErr.message,
			"type":    imageErrorType(apiErr.status),
			"code":    apiErr.code,
		},
	})
}

// imageClientRequest 是解析并校验后的客户端图片请求; multipart 请求正文保存在可重放的 BodyCache 中。
type imageClientRequest struct {
	kind        string // generations, edits 或 variations。
	groupName   string // 客户端请求的模型名, 即分组名称。
	isMultipart bool
	contentType string // multipart 请求的原始 Content-Type, 保留原始 boundary。
	boundary    string
	cache       *bodycache.BodyCache // 仅 multipart 使用, 支持多轮重试重放与流式改写。
	jsonBody    []byte               // 仅 generations 使用。
	size        int64
}

// ForwardImage 承载 /v1/images/generations, /v1/images/edits 与 /v1/images/variations 的原始透传。
// 图片接口没有跨协议转换的余地, 故不复用 Forward 的转换管线, 只做原始正文透传, 并沿用同一套分组选路,
// 授权校验, 冷却重试, 模型名改写, 渠道 Header 与参数覆盖以及请求状态统计。
// 上游地址取自渠道 BaseURL 与对应的图片路径字段, 只有登记了图片协议位的授权才参与选路。
func ForwardImage(kind string) gin.HandlerFunc {
	return func(c *gin.Context) {
		clientReq, apiErr := parseImageClientRequest(c, kind)
		if apiErr != nil {
			writeImageAPIError(c, apiErr)
			return
		}
		if clientReq.cache != nil {
			defer func() {
				_ = clientReq.cache.Close()
			}()
		}

		// API Key 限定了模型范围时只放行范围内的模型, 为空表示不限制。
		if allowed, ok := c.Get("supported_models"); ok {
			if names, _ := allowed.([]string); len(names) > 0 && !containsString(names, clientReq.groupName) {
				writeImageAPIError(c, newImageBadRequest("model not supported by this api key"))
				return
			}
		}

		group, err := op.GroupGetByNameForRelay(clientReq.groupName)
		if err != nil {
			writeImageAPIError(c, &imageAPIError{status: http.StatusNotFound, code: "model_not_found", message: "model not found"})
			return
		}

		// 图片正文可达数百 MB, 请求状态只登记体积占位符, 不留全文, 也绝不对二进制正文做 JSON 解析。
		requestBodyLog := fmt.Sprintf("<image request body omitted: %d bytes>", clientReq.size)
		request := newRequestState(c.Request.Context(), clientReq.groupName, "", group.ID, model.ProtocolOpenAIImage, requestBodyLog, c.GetInt("api_key_id"), extractClientInfo(c))
		ctx := request.requestCtx
		// 当前轮次预占的凭据并发槽; 退出与 panic 时兜底归还, 图片响应复制完成或重试前显式归还。
		var heldSlot *keyConcurrencySlot
		defer func() {
			heldSlot.Release()
		}()
		failuresByItem := make(map[int]int) // 各成员在本请求内的失败次数。
		totalAttempts := 0                  // 本请求已消耗的上游尝试与失败轮次总数。
		upstreamAttempts := 0
		var lastErr error

		for {
			if ctx.Err() != nil {
				request.markCanceled(ctx.Err(), "", nil)
				return
			}

			// 分组配置和成员随时可改, 故每轮重新读取。
			group, err = op.GroupGetByNameForRelay(clientReq.groupName)
			if err != nil {
				err = errors.New("model not found")
				request.markFailed(err, "", nil)
				writeImageAPIError(c, &imageAPIError{status: http.StatusNotFound, code: "model_not_found", message: err.Error()})
				return
			}
			loopPolicy := op.ResolveRoutePolicy(&group, nil)

			// 先解析成员凭据并发配置并取得唤醒通道快照, 选中失败后等待它避免丢失唤醒。
			capacityTargets := resolveKeyCapacityTargets(group.Items)
			notify := keyConcurrency.NotifyChan()
			var item model.GroupItem
			var capacityBlocked bool
			item, heldSlot, capacityBlocked = pickGroupItemWithCapacity(group, capacityTargets, nil)
			if item.ID == 0 {
				// 凭据并发全满时等待任意槽释放后重新选路, 不消耗总尝试次数也不冷却成员。
				if capacityBlocked {
					if err := keyConcurrency.WaitChan(ctx, notify); err != nil {
						request.markCanceled(ctx.Err(), "", nil)
						return
					}
					continue
				}
				break
			}

			grant, err := op.ChannelGrantGet(item.ChannelGrantID)
			if err != nil {
				releaseRouteProbe(group, item.ID)
				totalAttempts++
				recordRouteFailure(group, item.ID, loopPolicy.MemberMaxAttempts, loopPolicy)
				heldSlot.Release()
				heldSlot = nil
				lastErr = fmt.Errorf("member of group %q is not usable: %w", group.Name, err)
				if totalAttempts >= loopPolicy.MaxTotalAttempts {
					break
				}
				continue
			}
			channelModel := grant.ChannelModel
			channelKey := grant.ChannelKey
			if channelModel == nil || channelKey == nil {
				releaseRouteProbe(group, item.ID)
				totalAttempts++
				recordRouteFailure(group, item.ID, loopPolicy.MemberMaxAttempts, loopPolicy)
				heldSlot.Release()
				heldSlot = nil
				lastErr = fmt.Errorf("member of group %q is missing its model or key", group.Name)
				if totalAttempts >= loopPolicy.MaxTotalAttempts {
					break
				}
				continue
			}

			channel, err := op.ChannelGet(channelModel.ChannelID)
			if err != nil {
				releaseRouteProbe(group, item.ID)
				totalAttempts++
				recordRouteFailure(group, item.ID, loopPolicy.MemberMaxAttempts, loopPolicy)
				heldSlot.Release()
				heldSlot = nil
				lastErr = fmt.Errorf("channel of a member in group %q is unavailable: %w", group.Name, err)
				if totalAttempts >= loopPolicy.MaxTotalAttempts {
					break
				}
				continue
			}
			// 命中渠道后按分组策略来源解析本次实际生效的 Relay 配置。
			policy := op.ResolveRoutePolicy(&group, &channel)

			// 渠道在选路间隙可能刚进入定时关闭窗口或总开关被关闭: 按配置事实直接让位给下一成员,
			// 不消耗重试间隔, 避免对着当前不可用的渠道发起上游请求。
			if !channel.IsAvailableAt(time.Now()) {
				releaseRouteProbe(group, item.ID)
				recordRouteFailure(group, item.ID, policy.MemberMaxAttempts, policy)
				heldSlot.Release()
				heldSlot = nil
				lastErr = fmt.Errorf("channel %q is not available at this time", channel.Name)
				continue
			}

			// 只有登记了图片协议位的授权才参与选路: 未登记的成员按配置事实处理, 直接冷却让位给下一成员,
			// 不消耗重试间隔, 避免对着同一不可用配置反复等待。
			if grant.Protocols&model.ProtocolOpenAIImage == 0 {
				totalAttempts++
				recordRouteFailure(group, item.ID, policy.MemberMaxAttempts, policy)
				heldSlot.Release()
				heldSlot = nil
				lastErr = fmt.Errorf("channel %q model %q does not support image requests", channel.Name, channelModel.Name)
				if totalAttempts >= policy.MaxTotalAttempts {
					break
				}
				continue
			}

			roundCtx, cancelRoundCause := context.WithCancelCause(ctx)
			cancelRound := func() { cancelRoundCause(context.Canceled) }

			upstreamReq, buildErr := newImageUpstreamRequest(roundCtx, clientReq, channel, *channelKey, channelModel.Name, c.Request.Header, c.Request.URL.RawQuery)
			if buildErr != nil {
				cancelRound()
				releaseRouteProbe(group, item.ID)
				totalAttempts++
				recordRouteFailure(group, item.ID, policy.MemberMaxAttempts, policy)
				heldSlot.Release()
				heldSlot = nil
				lastErr = buildErr
				if totalAttempts >= policy.MaxTotalAttempts {
					break
				}
				continue
			}

			request.startRound(cancelRound, channel.ID, channel.Name, channelKey.Name, channelModel.Name, model.ProtocolOpenAIImage, channelKey.ID)
			roundStartedAt := time.Now()
			totalAttempts++
			upstreamAttempts++

			httpClient, closeIdle, clientErr := resolveUpstreamClient(channel, channelKey)
			if clientErr != nil {
				cancelRound()
				releaseRouteProbe(group, item.ID)
				request.finishRound(clientErr.Error())
				failuresByItem[item.ID]++
				lastErr = clientErr
				cooled := recordRouteFailure(group, item.ID, failuresByItem[item.ID], policy)
				heldSlot.Release()
				heldSlot = nil
				if totalAttempts >= policy.MaxTotalAttempts {
					break
				}
				if !cooled {
					if !request.wait(ctx, policy.MemberRetryIntervalSeconds) {
						return
					}
				}
				continue
			}

			response, doErr := httpClient.Do(upstreamReq)
			if doErr != nil {
				if closeIdle != nil {
					closeIdle()
				}
				if ctx.Err() != nil {
					cancelRound()
					releaseRouteProbe(group, item.ID)
					heldSlot.Release()
					heldSlot = nil
					request.markCanceled(ctx.Err(), "", nil)
					return
				}
				if context.Cause(roundCtx) == context.Canceled {
					cancelRound()
					releaseRouteProbe(group, item.ID)
					heldSlot.Release()
					heldSlot = nil
					continue
				}
				cancelRound()
				request.finishRound(doErr.Error())
				updateImageChannelStats(channel.ID, channelModel.ID, channelKey.ID, model.StatsMetrics{
					WaitTime:      time.Since(roundStartedAt).Milliseconds(),
					RequestFailed: 1,
				})
				failuresByItem[item.ID]++
				lastErr = doErr
				cooled := recordRouteFailure(group, item.ID, failuresByItem[item.ID], policy)
				heldSlot.Release()
				heldSlot = nil
				if totalAttempts >= policy.MaxTotalAttempts {
					break
				}
				if !cooled {
					if !request.wait(ctx, policy.MemberRetryIntervalSeconds) {
						return
					}
				}
				continue
			}

			// 上游返回确定性客户端错误(除超时与限流外的 4xx): 不重试, 原样透传上游状态与正文。
			if response.StatusCode >= 400 && !isRetryableImageStatus(response.StatusCode) {
				upstreamErr := fmt.Errorf("upstream responded %s", response.Status)
				request.finishRound(upstreamErr.Error())
				releaseRouteProbe(group, item.ID)
				streaming := isEventStreamContentType(response.Header.Get("Content-Type"))
				copyImageResponseHeaders(c.Writer.Header(), response.Header, streaming)
				if c.Writer.Header().Get("Content-Type") == "" {
					c.Header("Content-Type", "application/json")
				}
				c.Writer.WriteHeader(response.StatusCode)
				request.markCommitted(streaming)
				written, _, copyErr := copyImageResponseBody(c, response.Body, streaming, false)
				response.Body.Close()
				cancelRound()
				if closeIdle != nil {
					closeIdle()
				}
				// 上游响应正文复制完成后再归还凭据并发槽。
				heldSlot.Release()
				heldSlot = nil
				if streaming {
					request.finishStream()
				}
				updateImageChannelStats(channel.ID, channelModel.ID, channelKey.ID, model.StatsMetrics{
					WaitTime:      time.Since(roundStartedAt).Milliseconds(),
					RequestFailed: 1,
				})
				placeholder := fmt.Sprintf("<image response %d bytes>", written)
				if copyErr != nil {
					if ctx.Err() != nil {
						request.markCanceled(ctx.Err(), placeholder, nil)
					} else {
						request.markFailed(copyErr, placeholder, nil)
					}
					return
				}
				request.markFailed(upstreamErr, placeholder, nil)
				return
			}

			// 可重试的上游失败(超时, 限流与 5xx): 记录失败并按分组配置切换或等待下一轮。
			if response.StatusCode >= 400 {
				snippet, _ := io.ReadAll(io.LimitReader(response.Body, imageUpstreamErrorBodyLimit))
				response.Body.Close()
				if closeIdle != nil {
					closeIdle()
				}
				upstreamErr := fmt.Errorf("upstream responded %s", response.Status)
				if trimmed := strings.TrimSpace(string(snippet)); trimmed != "" {
					upstreamErr = fmt.Errorf("upstream responded %s: %s", response.Status, trimmed)
				}
				request.finishRound(upstreamErr.Error())
				if ctx.Err() != nil {
					cancelRound()
					releaseRouteProbe(group, item.ID)
					heldSlot.Release()
					heldSlot = nil
					request.markCanceled(ctx.Err(), "", nil)
					return
				}
				if context.Cause(roundCtx) == context.Canceled {
					cancelRound()
					releaseRouteProbe(group, item.ID)
					heldSlot.Release()
					heldSlot = nil
					continue
				}
				cancelRound()
				updateImageChannelStats(channel.ID, channelModel.ID, channelKey.ID, model.StatsMetrics{
					WaitTime:      time.Since(roundStartedAt).Milliseconds(),
					RequestFailed: 1,
				})
				failuresByItem[item.ID]++
				lastErr = upstreamErr
				cooled := recordRouteFailure(group, item.ID, failuresByItem[item.ID], policy)
				heldSlot.Release()
				heldSlot = nil
				if totalAttempts >= policy.MaxTotalAttempts {
					break
				}
				if !cooled {
					if !request.wait(ctx, policy.MemberRetryIntervalSeconds) {
						return
					}
				}
				continue
			}

			// 取得成功的上游响应: 记录路由成功并流式透传给客户端, 状态行一经写出即视为已提交。
			request.finishRound("")
			if ctx.Err() != nil {
				response.Body.Close()
				cancelRound()
				if closeIdle != nil {
					closeIdle()
				}
				releaseRouteProbe(group, item.ID)
				heldSlot.Release()
				heldSlot = nil
				request.markCanceled(ctx.Err(), "", nil)
				return
			}
			recordRouteSuccess(group, item.ID, policy)
			upstreamContentType := response.Header.Get("Content-Type")
			streaming := isEventStreamContentType(upstreamContentType)
			scanUsage := shouldScanImageUsage(upstreamContentType)
			copyImageResponseHeaders(c.Writer.Header(), response.Header, streaming)
			if c.Writer.Header().Get("Content-Type") == "" {
				c.Header("Content-Type", "application/json")
			}
			c.Writer.WriteHeader(response.StatusCode)
			request.markCommitted(streaming)

			written, imageUsage, copyErr := copyImageResponseBody(c, response.Body, streaming, scanUsage)
			response.Body.Close()
			cancelRound()
			if closeIdle != nil {
				closeIdle()
			}
			// 图片响应复制完成(含流式分块写出)后归还凭据并发槽。
			heldSlot.Release()
			heldSlot = nil
			if streaming {
				request.finishStream()
			}
			usage := imageUsage.toLLMUsage()
			metrics := usageMetrics(channelModel.Name, usage)
			metrics.WaitTime = time.Since(roundStartedAt).Milliseconds()
			placeholder := fmt.Sprintf("<image response %d bytes>", written)
			if copyErr != nil {
				metrics.RequestFailed = 1
				updateImageChannelStats(channel.ID, channelModel.ID, channelKey.ID, metrics)
				if ctx.Err() != nil {
					request.markCanceled(ctx.Err(), placeholder, usage)
				} else {
					request.markFailed(copyErr, placeholder, usage)
				}
				return
			}
			metrics.RequestSuccess = 1
			updateImageChannelStats(channel.ID, channelModel.ID, channelKey.ID, metrics)
			request.markSucceeded(placeholder, usage)
			return
		}

		if ctx.Err() != nil {
			request.markCanceled(ctx.Err(), "", nil)
			return
		}
		if upstreamAttempts == 0 {
			if lastErr == nil {
				lastErr = errors.New("no available channel for image request")
			} else {
				lastErr = fmt.Errorf("no available channel for image request: %w", lastErr)
			}
			request.markFailed(lastErr, "", nil)
			writeImageAPIError(c, &imageAPIError{status: http.StatusServiceUnavailable, code: "no_available_channel", message: lastErr.Error()})
			return
		}
		if lastErr == nil {
			lastErr = errors.New("all upstream attempts failed")
		} else {
			lastErr = fmt.Errorf("all upstream attempts failed: %w", lastErr)
		}
		request.markFailed(lastErr, "", nil)
		writeImageAPIError(c, &imageAPIError{status: http.StatusBadGateway, code: "upstream_failed", message: lastErr.Error()})
	}
}

// containsString 判断切片中是否包含目标值, 用于 API Key 模型范围校验。
func containsString(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}

// updateImageChannelStats 更新渠道, 模型与凭据三个维度的统计。
func updateImageChannelStats(channelID, channelModelID, channelKeyID int, metrics model.StatsMetrics) {
	_ = op.ChannelStatsUpdate(channelID, metrics)
	_ = op.ChannelModelStatsUpdate(channelModelID, metrics)
	_ = op.ChannelKeyStatsUpdate(channelKeyID, metrics)
}

// parseImageClientRequest 解析并校验客户端图片请求, 返回带状态码的请求级错误。
func parseImageClientRequest(c *gin.Context, kind string) (*imageClientRequest, *imageAPIError) {
	switch kind {
	case "generations":
		return parseImageGenerationRequest(c)
	case "edits", "variations":
		return parseImageMultipartRequest(c, kind)
	default:
		return nil, newImageBadRequest("unsupported image endpoint")
	}
}

// parseImageGenerationRequest 读取并校验 JSON 生成请求: 正文超过上限返回 413, 非法 JSON 或缺少 model 返回 400。
func parseImageGenerationRequest(c *gin.Context) (*imageClientRequest, *imageAPIError) {
	if c.Request.ContentLength > imageGenerationMaxBytes {
		return nil, &imageAPIError{
			status:  http.StatusRequestEntityTooLarge,
			code:    "request_too_large",
			message: fmt.Sprintf("image request body too large: max=%d bytes", imageGenerationMaxBytes),
		}
	}
	body, readErr := readImageBodyLimited(c.Request.Body, imageGenerationMaxBytes)
	if readErr != nil {
		return nil, readErr
	}
	if len(bytes.TrimSpace(body)) == 0 {
		return nil, newImageBadRequest("empty request body")
	}
	if !gjson.ValidBytes(body) {
		return nil, newImageBadRequest("invalid json")
	}
	root := gjson.ParseBytes(body)
	if !root.IsObject() {
		return nil, newImageBadRequest("request body must be a JSON object")
	}
	modelResult := root.Get("model")
	if !modelResult.Exists() {
		return nil, newImageBadRequest("model is required")
	}
	if modelResult.Type != gjson.String {
		return nil, newImageBadRequest("model must be a string")
	}
	modelName := strings.TrimSpace(modelResult.Str)
	if modelName == "" {
		return nil, newImageBadRequest("model is required")
	}
	return &imageClientRequest{
		kind:        "generations",
		groupName:   modelName,
		contentType: "application/json",
		jsonBody:    body,
		size:        int64(len(body)),
	}, nil
}

// readImageBodyLimited 读取有上限的 JSON 请求体; 超过 limit 返回 413 请求级错误。
func readImageBodyLimited(r io.Reader, limit int64) ([]byte, *imageAPIError) {
	data, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, newImageBadRequest("failed to read request body")
	}
	if int64(len(data)) > limit {
		return nil, &imageAPIError{
			status:  http.StatusRequestEntityTooLarge,
			code:    "request_too_large",
			message: fmt.Sprintf("image request body too large: max=%d bytes", limit),
		}
	}
	return data, nil
}

// parseImageMultipartRequest 读取 multipart 编辑/变体请求到可重放缓存并结合 boundary 校验和读出 model 字段。
func parseImageMultipartRequest(c *gin.Context, kind string) (*imageClientRequest, *imageAPIError) {
	contentType := c.Request.Header.Get("Content-Type")
	mediaType, params, err := mime.ParseMediaType(contentType)
	if err != nil || !strings.EqualFold(mediaType, "multipart/form-data") {
		return nil, newImageBadRequest("Content-Type must be multipart/form-data")
	}
	boundary := strings.TrimSpace(params["boundary"])
	if boundary == "" {
		return nil, newImageBadRequest("invalid multipart boundary")
	}
	cache, err := bodycache.New(c.Request.Body)
	if err != nil {
		var tooLarge *bodycache.BodyTooLargeError
		if errors.As(err, &tooLarge) {
			return nil, &imageAPIError{
				status:  http.StatusRequestEntityTooLarge,
				code:    "request_too_large",
				message: "image request body too large",
			}
		}
		return nil, newImageBadRequest("failed to read request body: " + err.Error())
	}
	modelName, err := probeMultipartModel(cache, boundary)
	if err != nil {
		_ = cache.Close()
		return nil, newImageBadRequest(err.Error())
	}
	return &imageClientRequest{
		kind:        kind,
		groupName:   modelName,
		isMultipart: true,
		contentType: contentType,
		boundary:    boundary,
		cache:       cache,
		size:        cache.Size(),
	}, nil
}

// probeMultipartModel 流式扫描整个 multipart 正文以校验结构并读出非文件 model 字段; 文件内容直接丢弃。
func probeMultipartModel(cache *bodycache.BodyCache, boundary string) (string, error) {
	reader, err := cache.NewReader()
	if err != nil {
		return "", fmt.Errorf("read multipart body: %w", err)
	}
	defer reader.Close()

	multipartReader := multipart.NewReader(reader, boundary)
	modelName := ""
	foundModel := false
	for {
		part, err := multipartReader.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return "", fmt.Errorf("invalid multipart body: %w", err)
		}
		if part.FormName() == "model" && part.FileName() == "" && !foundModel {
			value, readErr := io.ReadAll(io.LimitReader(part, 4096))
			if readErr != nil {
				_ = part.Close()
				return "", fmt.Errorf("read multipart model field: %w", readErr)
			}
			modelName = strings.TrimSpace(string(value))
			foundModel = true
			if _, drainErr := io.Copy(io.Discard, part); drainErr != nil {
				_ = part.Close()
				return "", fmt.Errorf("invalid multipart body: %w", drainErr)
			}
		} else if _, drainErr := io.Copy(io.Discard, part); drainErr != nil {
			_ = part.Close()
			return "", fmt.Errorf("invalid multipart body: %w", drainErr)
		}
		_ = part.Close()
	}
	if !foundModel || modelName == "" {
		return "", errors.New("model is required")
	}
	return modelName, nil
}

// writeMultipartWithModel 把缓存中的 multipart 正文逐个 part 流式改写: 仅非文件的 model 字段替换为真实上游模型名,
// 其余字段与文件二进制内容原样转发, 并保留原始 boundary。
func writeMultipartWithModel(dst io.Writer, cache *bodycache.BodyCache, boundary, modelName string) error {
	src, err := cache.NewReader()
	if err != nil {
		return err
	}
	defer src.Close()

	multipartReader := multipart.NewReader(src, boundary)
	multipartWriter := multipart.NewWriter(dst)
	if err := multipartWriter.SetBoundary(boundary); err != nil {
		return fmt.Errorf("preserve multipart boundary: %w", err)
	}
	foundModel := false
	for {
		part, err := multipartReader.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("read multipart body: %w", err)
		}
		header := make(textproto.MIMEHeader, len(part.Header))
		for key, values := range part.Header {
			cloned := make([]string, len(values))
			copy(cloned, values)
			header[key] = cloned
		}
		if part.FormName() == "model" && part.FileName() == "" && !foundModel {
			// 新模型名长度与原值不同, 去掉可能残留的 part 级 Content-Length 以免长度失真。
			header.Del("Content-Length")
			partWriter, createErr := multipartWriter.CreatePart(header)
			if createErr != nil {
				_ = part.Close()
				return fmt.Errorf("write multipart body: %w", createErr)
			}
			if _, copyErr := io.Copy(io.Discard, part); copyErr != nil {
				_ = part.Close()
				return fmt.Errorf("read multipart body: %w", copyErr)
			}
			if _, writeErr := io.WriteString(partWriter, modelName); writeErr != nil {
				_ = part.Close()
				return fmt.Errorf("write multipart body: %w", writeErr)
			}
			foundModel = true
			_ = part.Close()
			continue
		}
		partWriter, createErr := multipartWriter.CreatePart(header)
		if createErr != nil {
			_ = part.Close()
			return fmt.Errorf("write multipart body: %w", createErr)
		}
		if _, copyErr := io.Copy(partWriter, part); copyErr != nil {
			_ = part.Close()
			return fmt.Errorf("write multipart body: %w", copyErr)
		}
		_ = part.Close()
	}
	if !foundModel {
		return errors.New("multipart image request has no model field")
	}
	if err := multipartWriter.Close(); err != nil {
		return fmt.Errorf("close multipart body: %w", err)
	}
	return nil
}

// newMultipartPipeBody 返回一个通过 io.Pipe 现场重写并流式读出 multipart 正文的 ReadCloser;
// 每次重试调用都从 BodyCache 重新读取, 不在内存中克隆大正文。
func newMultipartPipeBody(cache *bodycache.BodyCache, boundary, modelName string) io.ReadCloser {
	pipeReader, pipeWriter := io.Pipe()
	go func() {
		if err := writeMultipartWithModel(pipeWriter, cache, boundary, modelName); err != nil {
			_ = pipeWriter.CloseWithError(err)
			return
		}
		_ = pipeWriter.Close()
	}()
	return pipeReader
}

// imageUpstreamPath 返回图片接口在该渠道上的请求路径; 渠道落库时已补齐默认值, 此处仍兜底直接构造的渠道。
func imageUpstreamPath(channel model.Channel, kind string) string {
	switch kind {
	case "edits":
		if path := strings.TrimSpace(channel.OpenAIImageEditPath); path != "" {
			return path
		}
		return "/v1/images/edits"
	case "variations":
		if path := strings.TrimSpace(channel.OpenAIImageVariationPath); path != "" {
			return path
		}
		return "/v1/images/variations"
	default:
		if path := strings.TrimSpace(channel.OpenAIImageGenerationPath); path != "" {
			return path
		}
		return "/v1/images/generations"
	}
}

// buildImageUpstreamURL 按渠道 BaseURL 与图片路径拼接上游地址; 与聊天出站一致, ## 结尾表示完整地址不再拼路径。
func buildImageUpstreamURL(channel model.Channel, kind, rawQuery string) (string, error) {
	base := strings.TrimSpace(channel.BaseURL)
	if base == "" {
		return "", errors.New("channel base url is required")
	}
	target := ""
	if strings.HasSuffix(base, "##") {
		target = strings.TrimSuffix(base, "##")
	} else {
		if strings.HasSuffix(base, "#") {
			base = strings.TrimSuffix(base, "#")
		}
		target = strings.TrimRight(base, "/") + imageUpstreamPath(channel, kind)
	}
	if rawQuery != "" {
		if strings.Contains(target, "?") {
			target += "&" + rawQuery
		} else {
			target += "?" + rawQuery
		}
	}
	return target, nil
}

// newImageUpstreamRequest 构造本轮上游请求:
// - multipart 通过 BodyCache 流式重写 model 字段, 不改动二进制正文, 且不应用 JSON 参数覆盖以免破坏正文;
// - JSON 生成请求只改写 model, 其余字段原样保留, 并按渠道 ParamOverride 覆盖参数(不允许改 model 与 stream);
// - 渠道自定义 Header 始终应用, 敏感 Header 不覆盖已写入的认证头。
func newImageUpstreamRequest(ctx context.Context, clientReq *imageClientRequest, channel model.Channel, channelKey model.ChannelKey, modelName string, clientHeaders http.Header, rawQuery string) (*http.Request, error) {
	target, err := buildImageUpstreamURL(channel, clientReq.kind, rawQuery)
	if err != nil {
		return nil, err
	}

	var bodyReader io.Reader
	contentType := clientReq.contentType
	if clientReq.isMultipart {
		contentType = clientReq.contentType
		bodyReader = newMultipartPipeBody(clientReq.cache, clientReq.boundary, modelName)
	} else {
		body := clientReq.jsonBody
		if strings.TrimSpace(channel.ParamOverride) != "" {
			overridden, overrideErr := applyParamOverride(channel.ParamOverride, body)
			if overrideErr != nil {
				return nil, overrideErr
			}
			body = overridden
		}
		body, err = sjson.SetBytes(body, "model", modelName)
		if err != nil {
			return nil, fmt.Errorf("rewrite image request model: %w", err)
		}
		bodyReader = bytes.NewReader(body)
		contentType = "application/json"
	}

	upstreamReq, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bodyReader)
	if err != nil {
		if closer, ok := bodyReader.(io.Closer); ok {
			_ = closer.Close()
		}
		return nil, err
	}

	for key, values := range clientHeaders {
		lower := strings.ToLower(key)
		if imageRequestSkipHeaders[lower] || strings.HasPrefix(lower, "cf-") || strings.HasPrefix(lower, "cdn-") {
			continue
		}
		for _, value := range values {
			upstreamReq.Header.Add(key, value)
		}
	}
	upstreamReq.Header.Set("Content-Type", contentType)
	accept := strings.TrimSpace(clientHeaders.Get("Accept"))
	if accept == "" {
		accept = "*/*"
	}
	upstreamReq.Header.Set("Accept", accept)
	upstreamReq.Header.Set("Authorization", "Bearer "+channelKey.Key)
	if clientHeaders.Get("User-Agent") == "" {
		// 避免 Go 默认 User-Agent 泄露到上游。
		upstreamReq.Header.Set("User-Agent", "")
	}
	applyChannelCustomHeaders(upstreamReq.Header, channel.CustomHeader, clientHeaders.Get)
	return upstreamReq, nil
}

// isRetryableImageStatus 判断上游状态码是否值得切换成员或等待重试: 超时, 限流与 5xx 可重试, 其余 4xx 视为确定性客户端错误。
func isRetryableImageStatus(status int) bool {
	switch status {
	case http.StatusRequestTimeout, http.StatusTooManyRequests:
		return true
	}
	return status >= 500
}

// isEventStreamContentType 大小写不敏感地判断响应是否为 SSE 流。
func isEventStreamContentType(contentType string) bool {
	mediaType, _, err := mime.ParseMediaType(contentType)
	if err != nil {
		return strings.HasPrefix(strings.ToLower(strings.TrimSpace(contentType)), "text/event-stream")
	}
	return strings.EqualFold(mediaType, "text/event-stream")
}

// shouldScanImageUsage 限定只扫描 JSON 与 SSE 响应中的 usage, 二进制图片响应绝不扫描或反序列化。
func shouldScanImageUsage(contentType string) bool {
	mediaType, _, err := mime.ParseMediaType(contentType)
	if err != nil {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(mediaType)) {
	case "application/json", "text/event-stream":
		return true
	default:
		return false
	}
}

// copyImageResponseHeaders 把上游响应头写入客户端响应, 过滤逐跳头与 Content-Length; SSE 追加禁缓存与禁用反向代理缓冲头。
func copyImageResponseHeaders(dst, src http.Header, streaming bool) {
	connectionHeaders := make(map[string]bool)
	for _, value := range src.Values("Connection") {
		for _, token := range strings.Split(value, ",") {
			if name := strings.ToLower(strings.TrimSpace(token)); name != "" {
				connectionHeaders[name] = true
			}
		}
	}
	for key, values := range src {
		lower := strings.ToLower(key)
		if imageHopByHopHeaders[lower] || connectionHeaders[lower] {
			continue
		}
		cloned := make([]string, len(values))
		copy(cloned, values)
		dst[key] = cloned
	}
	if streaming {
		dst.Set("Cache-Control", "no-cache")
		dst.Set("X-Accel-Buffering", "no")
	}
}

// copyImageResponseBody 把上游响应正文按固定缓冲区流式写给客户端; SSE 每块刷出, 仅对允许的文本内容扫描 usage。
func copyImageResponseBody(c *gin.Context, src io.Reader, streaming, scanUsage bool) (int64, *imageUsage, error) {
	var scanner *usageScanner
	if scanUsage {
		scanner = newUsageScanner()
	}
	buf := make([]byte, imageCopyBufferSize)
	var written int64
	var usage *imageUsage
	for {
		n, readErr := src.Read(buf)
		if n > 0 {
			chunk := buf[:n]
			if scanner != nil {
				scanner.Feed(chunk)
			}
			writtenNow, writeErr := c.Writer.Write(chunk)
			written += int64(writtenNow)
			if streaming {
				c.Writer.Flush()
			}
			if writeErr != nil {
				if scanner != nil {
					usage = scanner.Usage()
				}
				return written, usage, writeErr
			}
			if writtenNow != n {
				if scanner != nil {
					usage = scanner.Usage()
				}
				return written, usage, io.ErrShortWrite
			}
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				if scanner != nil {
					usage = scanner.Usage()
				}
				return written, usage, nil
			}
			if scanner != nil {
				usage = scanner.Usage()
			}
			return written, usage, readErr
		}
	}
}

// imageUsage 是图片接口响应中可选的 usage 子对象, 兼容 input/output 与 prompt/completion 两种命名。
type imageUsage struct {
	InputTokens      int64 `json:"input_tokens"`
	OutputTokens     int64 `json:"output_tokens"`
	TotalTokens      int64 `json:"total_tokens"`
	PromptTokens     int64 `json:"prompt_tokens"`
	CompletionTokens int64 `json:"completion_tokens"`
}

func (u *imageUsage) hasValues() bool {
	if u == nil {
		return false
	}
	return u.InputTokens != 0 || u.OutputTokens != 0 || u.TotalTokens != 0 || u.PromptTokens != 0 || u.CompletionTokens != 0
}

// toLLMUsage 把图片 usage 转成统一用量对象; 没有任何计数时返回 nil。
func (u *imageUsage) toLLMUsage() *llm.Usage {
	if !u.hasValues() {
		return nil
	}
	prompt := u.InputTokens
	if prompt == 0 {
		prompt = u.PromptTokens
	}
	completion := u.OutputTokens
	if completion == 0 {
		completion = u.CompletionTokens
	}
	total := u.TotalTokens
	if total == 0 {
		total = prompt + completion
	}
	return &llm.Usage{PromptTokens: prompt, CompletionTokens: completion, TotalTokens: total}
}

// usageScanner 逐字节扫描 JSON 或 SSE 文本, 只定位并解析第一个非空 "usage" 子对象,
// 避免为提取用量整体反序列化包含巨大 b64_json 的图片响应。
type usageScanner struct {
	pattern        []byte
	matchIdx       int
	stage          int // 0 匹配键名, 1 等待冒号, 2 等待对象起始, 3 收集对象。
	collecting     bool
	braceDepth     int
	inString       bool
	escape         bool
	buf            bytes.Buffer
	usage          *imageUsage
	done           bool
	maxCollectSize int
}

func newUsageScanner() *usageScanner {
	return &usageScanner{
		pattern:        []byte(`"usage"`),
		maxCollectSize: imageUsageMaxCollectSize,
	}
}

// Feed 逐字节扫描输入, 定位 "usage": {...} 并仅解析 usage 子对象。
func (s *usageScanner) Feed(p []byte) {
	if s.done || len(p) == 0 {
		return
	}
	for _, b := range p {
		if s.done {
			return
		}
		if s.collecting {
			if s.buf.Len() >= s.maxCollectSize {
				s.done = true
				s.collecting = false
				return
			}
			s.buf.WriteByte(b)
			if s.inString {
				if s.escape {
					s.escape = false
				} else if b == '\\' {
					s.escape = true
				} else if b == '"' {
					s.inString = false
				}
				continue
			}
			if b == '"' {
				s.inString = true
				continue
			}
			switch b {
			case '{':
				s.braceDepth++
			case '}':
				s.braceDepth--
				if s.braceDepth == 0 {
					var parsed imageUsage
					s.collecting = false
					if err := json.Unmarshal(s.buf.Bytes(), &parsed); err == nil && parsed.hasValues() {
						s.usage = &parsed
						s.done = true
						return
					}
					// 空 usage 或解析结果无有效计数时继续向后扫描。
					s.buf.Reset()
					s.stage = 0
					s.matchIdx = 0
					s.inString = false
					s.escape = false
					continue
				}
			}
			continue
		}

		switch s.stage {
		case 0:
			if b == s.pattern[s.matchIdx] {
				s.matchIdx++
				if s.matchIdx == len(s.pattern) {
					s.stage = 1
					s.matchIdx = 0
				}
			} else if b == s.pattern[0] {
				s.matchIdx = 1
			} else {
				s.matchIdx = 0
			}
		case 1:
			if b == ' ' || b == '\t' || b == '\n' || b == '\r' {
				continue
			}
			if b == ':' {
				s.stage = 2
				continue
			}
			s.stage = 0
			if b == s.pattern[0] {
				s.matchIdx = 1
			}
		case 2:
			if b == ' ' || b == '\t' || b == '\n' || b == '\r' {
				continue
			}
			if b == '{' {
				s.collecting = true
				s.braceDepth = 1
				s.buf.Reset()
				s.buf.WriteByte('{')
				s.inString = false
				s.escape = false
				s.stage = 3
				continue
			}
			s.stage = 0
			if b == s.pattern[0] {
				s.matchIdx = 1
			}
		}
	}
}

func (s *usageScanner) Usage() *imageUsage {
	return s.usage
}

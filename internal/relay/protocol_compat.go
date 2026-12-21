package relay

import (
	"sync"
	"time"

	"github.com/bestruirui/octopus/internal/model"
)

const protocolCompatTTL = 30 * time.Minute // 单个渠道模型的协议兼容记忆时长。

type protocolCompatKey struct {
	channelID int
	modelName string
}

type protocolCompatEntry struct {
	preferred      model.Protocol
	preferredUntil time.Time
	failedUntil    map[model.Protocol]time.Time
}

// protocolCompatCache 记录每个 (channel_id, model_name) 最近验证通过与已知不兼容的协议,
// 避免每次跨协议请求都重复撞击已知不可用的端点(例如 OpenAI 专用中转的 /v1/messages)。
var protocolCompatCache = struct {
	sync.Mutex
	entries map[protocolCompatKey]*protocolCompatEntry
}{
	entries: make(map[protocolCompatKey]*protocolCompatEntry),
}

// recordProtocolIncompatible 标记某渠道模型上的目标协议暂不兼容, 在 TTL 内降级到候选末尾。
func recordProtocolIncompatible(channelID int, modelName string, protocol model.Protocol) {
	if channelID <= 0 || modelName == "" || protocol&chatProtocolMask == 0 {
		return
	}
	now := time.Now()
	until := now.Add(protocolCompatTTL)
	key := protocolCompatKey{channelID: channelID, modelName: modelName}

	protocolCompatCache.Lock()
	defer protocolCompatCache.Unlock()

	entry := protocolCompatCache.entries[key]
	if entry == nil {
		entry = &protocolCompatEntry{failedUntil: make(map[model.Protocol]time.Time)}
		protocolCompatCache.entries[key] = entry
	}
	if entry.failedUntil == nil {
		entry.failedUntil = make(map[model.Protocol]time.Time)
	}
	entry.failedUntil[protocol] = until
	if entry.preferred == protocol {
		entry.preferred = 0
		entry.preferredUntil = time.Time{}
	}
}

// recordProtocolWorking 记录某渠道模型上实际跑通的协议, 清除其不兼容标记并记录为近期可用协议。
func recordProtocolWorking(channelID int, modelName string, protocol model.Protocol) {
	if channelID <= 0 || modelName == "" || protocol&chatProtocolMask == 0 {
		return
	}
	now := time.Now()
	key := protocolCompatKey{channelID: channelID, modelName: modelName}

	protocolCompatCache.Lock()
	defer protocolCompatCache.Unlock()

	entry := protocolCompatCache.entries[key]
	if entry == nil {
		// 仅在已有失败记录或曾经降级时才需持久化缓存; 直接首次即通不额外占用 map。
		return
	}
	delete(entry.failedUntil, protocol)
	entry.preferred = protocol
	entry.preferredUntil = now.Add(protocolCompatTTL)
}

// applyLearnedProtocolOrder 依据历史兼容记忆重排候选协议:
// 已知不兼容的协议移至末尾(仍保留作最终兜底); 若原首选已标记不兼容且存在已验证可用协议, 将其提到首位。
func applyLearnedProtocolOrder(channelID int, modelName string, protocols []model.Protocol) []model.Protocol {
	if channelID <= 0 || modelName == "" || len(protocols) <= 1 {
		return protocols
	}
	now := time.Now()
	key := protocolCompatKey{channelID: channelID, modelName: modelName}

	protocolCompatCache.Lock()
	entry := protocolCompatCache.entries[key]
	if entry == nil {
		protocolCompatCache.Unlock()
		return protocols
	}
	var preferred model.Protocol
	if entry.preferred != 0 && now.Before(entry.preferredUntil) {
		preferred = entry.preferred
	}
	failed := make(map[model.Protocol]bool, len(entry.failedUntil))
	for p, until := range entry.failedUntil {
		if now.Before(until) {
			failed[p] = true
		} else {
			delete(entry.failedUntil, p)
		}
	}
	if len(failed) == 0 && preferred == 0 {
		delete(protocolCompatCache.entries, key)
		protocolCompatCache.Unlock()
		return protocols
	}
	protocolCompatCache.Unlock()

	if len(failed) == 0 {
		return protocols
	}

	healthy := make([]model.Protocol, 0, len(protocols))
	demoted := make([]model.Protocol, 0, len(protocols))
	firstDemoted := failed[protocols[0]]

	for _, p := range protocols {
		if failed[p] {
			demoted = append(demoted, p)
		} else {
			healthy = append(healthy, p)
		}
	}

	// 若原首选已被标记不兼容, 优先把此前已验证可用的协议放到最前面。
	if firstDemoted && preferred != 0 && !failed[preferred] {
		for i, p := range healthy {
			if p == preferred && i > 0 {
				reordered := make([]model.Protocol, 0, len(healthy))
				reordered = append(reordered, preferred)
				reordered = append(reordered, healthy[:i]...)
				reordered = append(reordered, healthy[i+1:]...)
				healthy = reordered
				break
			}
		}
	}

	return append(healthy, demoted...)
}

// ResetChannelProtocolCompat 清除指定渠道的协议兼容缓存, 在渠道配置更新或删除时调用。
func ResetChannelProtocolCompat(channelID int) {
	if channelID <= 0 {
		return
	}
	protocolCompatCache.Lock()
	defer protocolCompatCache.Unlock()
	for key := range protocolCompatCache.entries {
		if key.channelID == channelID {
			delete(protocolCompatCache.entries, key)
		}
	}
}

func resetAllProtocolCompat() {
	protocolCompatCache.Lock()
	defer protocolCompatCache.Unlock()
	clear(protocolCompatCache.entries)
}

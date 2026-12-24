package accounttest

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"unicode/utf8"
)

const (
	capabilityHistoryMaxBatches       = 30
	capabilityHistoryMaxItemsPerBatch = 50
	capabilityHistoryReplyLimit       = 4 * 1024
	capabilityHistoryMaxBytes         = 16 * 1024 * 1024
)

var capabilityHistoryMu sync.Mutex

type capabilityHistoryFile struct {
	Batches []CapabilityHistoryBatch `json:"batches"`
}

// CapabilityHistoryPath returns the persisted capability benchmark history path.
func CapabilityHistoryPath() string {
	if value := strings.TrimSpace(os.Getenv("OCTONEXUS_CAPABILITY_HISTORY")); value != "" {
		return value
	}
	return filepath.Join(DataDir(), "account_test_capability_history.json")
}

func readCapabilityHistoryLocked() capabilityHistoryFile {
	path := CapabilityHistoryPath()
	data, err := os.ReadFile(path)
	if err != nil {
		return capabilityHistoryFile{Batches: []CapabilityHistoryBatch{}}
	}
	var file capabilityHistoryFile
	if err := json.Unmarshal(data, &file); err != nil {
		return capabilityHistoryFile{Batches: []CapabilityHistoryBatch{}}
	}
	if file.Batches == nil {
		file.Batches = []CapabilityHistoryBatch{}
	}
	return file
}

func writeCapabilityHistoryLocked(file capabilityHistoryFile) error {
	path := CapabilityHistoryPath()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(file, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// AppendCapabilityHistory stores one capability result, grouping targets by BatchID.
func AppendCapabilityHistory(result CapabilityResult) error {
	capabilityHistoryMu.Lock()
	defer capabilityHistoryMu.Unlock()
	file := readCapabilityHistoryLocked()
	result = sanitizeCapabilityResultForHistory(result)
	batchID := result.BatchID
	if batchID == "" {
		batchID = result.ID
		result.BatchID = batchID
	}
	index := -1
	for i := range file.Batches {
		if file.Batches[i].ID == batchID {
			index = i
			break
		}
	}
	if index < 0 {
		file.Batches = append(file.Batches, CapabilityHistoryBatch{
			ID:           batchID,
			CreatedAt:    result.StartedAt,
			Effort:       result.Effort,
			CaseIDs:      result.CaseIDs,
			CustomPrompt: result.CustomPrompt,
			Items:        []CapabilityResult{result},
		})
	} else {
		file.Batches[index].Items = append(file.Batches[index].Items, result)
		if len(file.Batches[index].Items) > capabilityHistoryMaxItemsPerBatch {
			file.Batches[index].Items = file.Batches[index].Items[len(file.Batches[index].Items)-capabilityHistoryMaxItemsPerBatch:]
		}
	}
	sort.SliceStable(file.Batches, func(i, j int) bool {
		return file.Batches[i].CreatedAt > file.Batches[j].CreatedAt
	})
	if len(file.Batches) > capabilityHistoryMaxBatches {
		file.Batches = file.Batches[:capabilityHistoryMaxBatches]
	}
	trimCapabilityHistorySize(&file, capabilityHistoryMaxBytes)
	return writeCapabilityHistoryLocked(file)
}

// ListCapabilityHistory returns persisted capability batches ordered newest first.
func ListCapabilityHistory() CapabilityHistoryResponse {
	capabilityHistoryMu.Lock()
	defer capabilityHistoryMu.Unlock()
	file := readCapabilityHistoryLocked()
	sort.SliceStable(file.Batches, func(i, j int) bool {
		return file.Batches[i].CreatedAt > file.Batches[j].CreatedAt
	})
	trimCapabilityHistorySize(&file, capabilityHistoryMaxBytes)
	return CapabilityHistoryResponse{Batches: file.Batches}
}

// DeleteCapabilityHistoryBatch removes one capability batch.
func DeleteCapabilityHistoryBatch(batchID string) error {
	capabilityHistoryMu.Lock()
	defer capabilityHistoryMu.Unlock()
	file := readCapabilityHistoryLocked()
	next := file.Batches[:0]
	for _, batch := range file.Batches {
		if batch.ID != batchID {
			next = append(next, batch)
		}
	}
	file.Batches = next
	return writeCapabilityHistoryLocked(file)
}

// ClearCapabilityHistory removes every persisted capability batch.
func ClearCapabilityHistory() error {
	capabilityHistoryMu.Lock()
	defer capabilityHistoryMu.Unlock()
	if err := os.Remove(CapabilityHistoryPath()); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func sanitizeCapabilityResultForHistory(result CapabilityResult) CapabilityResult {
	sanitized := result
	sanitized.Cases = append([]CapabilityCaseResult(nil), result.Cases...)
	for i := range sanitized.Cases {
		if len(sanitized.Cases[i].Reply) > capabilityHistoryReplyLimit {
			sanitized.Cases[i].Reply = truncateHistoryReply(sanitized.Cases[i].Reply, capabilityHistoryReplyLimit)
		}
	}
	return sanitized
}

func truncateHistoryReply(text string, limit int) string {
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

func trimCapabilityHistorySize(file *capabilityHistoryFile, maxBytes int) {
	for {
		data, err := json.MarshalIndent(file, "", "  ")
		if err != nil || len(data) <= maxBytes {
			return
		}
		if len(file.Batches) > 1 {
			file.Batches = file.Batches[:len(file.Batches)-1]
			continue
		}
		if len(file.Batches) == 1 && len(file.Batches[0].Items) > 1 {
			// Keep the newest items in a single oversized batch.
			file.Batches[0].Items = file.Batches[0].Items[1:]
			continue
		}
		return
	}
}

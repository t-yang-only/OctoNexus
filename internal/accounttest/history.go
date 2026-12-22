package accounttest

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"sync"

	"github.com/charmbracelet/log"
)

const (
	historyMaxBatches       = 30
	historyMaxItemsPerBatch = 50
)

var historyMu sync.Mutex

type historyFile struct {
	Batches []HistoryBatch `json:"batches"`
}

func readHistoryLocked() historyFile {
	path := HistoryPath()
	data, err := os.ReadFile(path)
	if err != nil {
		return historyFile{Batches: []HistoryBatch{}}
	}
	var file historyFile
	if err := json.Unmarshal(data, &file); err != nil {
		log.Warn("account test history is corrupt", "path", path, "error", err)
		return historyFile{Batches: []HistoryBatch{}}
	}
	if file.Batches == nil {
		file.Batches = []HistoryBatch{}
	}
	return file
}

func writeHistoryLocked(file historyFile) error {
	path := HistoryPath()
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

// AppendHistory stores one fingerprint result, grouping targets by BatchID.
func AppendHistory(result FingerprintResult) error {
	historyMu.Lock()
	defer historyMu.Unlock()
	file := readHistoryLocked()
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
		file.Batches = append(file.Batches, HistoryBatch{
			ID:        batchID,
			CreatedAt: result.StartedAt,
			Effort:    result.Effort,
			Items:     []FingerprintResult{result},
		})
	} else {
		file.Batches[index].Items = append(file.Batches[index].Items, result)
		if len(file.Batches[index].Items) > historyMaxItemsPerBatch {
			file.Batches[index].Items = file.Batches[index].Items[len(file.Batches[index].Items)-historyMaxItemsPerBatch:]
		}
	}
	sort.SliceStable(file.Batches, func(i, j int) bool {
		return file.Batches[i].CreatedAt > file.Batches[j].CreatedAt
	})
	if len(file.Batches) > historyMaxBatches {
		file.Batches = file.Batches[:historyMaxBatches]
	}
	return writeHistoryLocked(file)
}

// ListHistory returns persisted batches ordered newest first.
func ListHistory() HistoryResponse {
	historyMu.Lock()
	defer historyMu.Unlock()
	file := readHistoryLocked()
	sort.SliceStable(file.Batches, func(i, j int) bool {
		return file.Batches[i].CreatedAt > file.Batches[j].CreatedAt
	})
	return HistoryResponse{Batches: file.Batches}
}

// DeleteHistoryBatch removes one batch; unknown IDs are a no-op.
func DeleteHistoryBatch(batchID string) error {
	historyMu.Lock()
	defer historyMu.Unlock()
	file := readHistoryLocked()
	next := file.Batches[:0]
	for _, batch := range file.Batches {
		if batch.ID != batchID {
			next = append(next, batch)
		}
	}
	file.Batches = next
	return writeHistoryLocked(file)
}

// ClearHistory removes every persisted fingerprint batch.
func ClearHistory() error {
	historyMu.Lock()
	defer historyMu.Unlock()
	if err := os.Remove(HistoryPath()); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

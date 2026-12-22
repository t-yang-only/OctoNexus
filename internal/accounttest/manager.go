package accounttest

import (
	"context"
	"errors"
	"os"
	"sync"
	"time"

	"github.com/bestruirui/octopus/internal/accounttest/dubias"
)

const fingerprintTTL = 24 * time.Hour

// Manager owns the cached Dubias detector and its metadata.
type Manager struct {
	mu       sync.Mutex
	detector *dubias.Detector
	status   FingerprintStatus
}

// Fingerprints is the process-wide fingerprint reference manager.
var Fingerprints = &Manager{}

func newStatus() FingerprintStatus {
	source := dubias.DefaultDataURLs[0]
	return FingerprintStatus{SourceURL: source, Stale: true}
}

func (m *Manager) loadCacheLocked() bool {
	path := FingerprintCachePath()
	cached, err := dubias.ReadCache(path)
	if err != nil {
		return false
	}
	checkedAt := cached.CheckedAt
	if info, statErr := os.Stat(path); statErr == nil {
		checkedAt = info.ModTime()
	}
	stale := checkedAt.IsZero() || time.Since(checkedAt) >= fingerprintTTL
	m.detector = cached.Detector
	m.status = FingerprintStatus{
		Ready:          true,
		DetectorSHA256: cached.Version,
		BuiltAt:        cached.Detector.BuiltAt(),
		ModelCount:     cached.Detector.ModelCount(),
		SampleCount:    cached.Detector.SampleCount(),
		LastCheckedAt:  checkedAt.UnixMilli(),
		Stale:          stale,
		SourceURL:      dubias.DefaultDataURLs[0],
	}
	return true
}

// Status returns the reference bank status without triggering network downloads.
func (m *Manager) Status() FingerprintStatus {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.detector == nil {
		if m.loadCacheLocked() {
			return m.status
		}
		if m.status.SourceURL == "" {
			m.status = newStatus()
		}
		return m.status
	}
	if m.status.LastCheckedAt > 0 {
		checked := time.UnixMilli(m.status.LastCheckedAt)
		m.status.Stale = time.Since(checked) >= fingerprintTTL
	}
	return m.status
}

// Refresh checks the published reference data and downloads it when the detector changed.
func (m *Manager) Refresh(ctx context.Context) FingerprintStatus {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.detector == nil {
		m.loadCacheLocked()
	}
	version := ""
	if m.detector != nil {
		version = m.detector.DetectorVersion()
	}
	options := dubias.LoadOptions{Cache: FingerprintCachePath()}
	_, err := dubias.Refresh(ctx, options, version)
	if err != nil {
		if m.status.SourceURL == "" {
			m.status = newStatus()
		}
		m.status.Error = err.Error()
		return m.status
	}
	// Refresh touches the cache even when the detector version is unchanged.
	if !m.loadCacheLocked() {
		m.status.Error = "reference data cache is missing or invalid"
	}
	return m.status
}

// Ensure returns a loaded detector, downloading the reference bank on first use when necessary.
func (m *Manager) Ensure(ctx context.Context) (*dubias.Detector, FingerprintStatus, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.detector == nil {
		m.loadCacheLocked()
	}
	if m.detector == nil {
		version := ""
		options := dubias.LoadOptions{Cache: FingerprintCachePath()}
		if _, err := dubias.Refresh(ctx, options, version); err != nil {
			if m.status.SourceURL == "" {
				m.status = newStatus()
			}
			m.status.Error = err.Error()
			return nil, m.status, err
		}
		if !m.loadCacheLocked() {
			err := errors.New("reference data cache is missing or invalid")
			if m.status.SourceURL == "" {
				m.status = newStatus()
			}
			m.status.Error = err.Error()
			return nil, m.status, err
		}
	} else if m.status.LastCheckedAt > 0 {
		m.status.Stale = time.Since(time.UnixMilli(m.status.LastCheckedAt)) >= fingerprintTTL
	}
	return m.detector, m.status, nil
}

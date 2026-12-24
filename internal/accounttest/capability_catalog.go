package accounttest

import (
	_ "embed"
	"encoding/json"
	"sync"
)

//go:embed capability_catalog.json
var capabilityCatalogJSON []byte

var (
	capabilityCatalogOnce sync.Once
	capabilityCatalogData CapabilityCatalog
	capabilityCatalogByID map[string]CapabilityCatalogCase
	capabilityCatalogErr  error
)

func loadCapabilityCatalog() {
	capabilityCatalogOnce.Do(func() {
		capabilityCatalogByID = make(map[string]CapabilityCatalogCase)
		if err := json.Unmarshal(capabilityCatalogJSON, &capabilityCatalogData); err != nil {
			capabilityCatalogErr = err
			return
		}
		for _, entry := range capabilityCatalogData.Cases {
			capabilityCatalogByID[entry.ID] = entry
		}
	})
}

// CapabilityCatalogData returns the embedded Cockpit Tools capability catalog.
func CapabilityCatalogData() (CapabilityCatalog, error) {
	loadCapabilityCatalog()
	return capabilityCatalogData, capabilityCatalogErr
}

// CapabilityCaseByID resolves one catalog entry by its stable id.
func CapabilityCaseByID(id string) (CapabilityCatalogCase, bool) {
	loadCapabilityCatalog()
	entry, ok := capabilityCatalogByID[id]
	return entry, ok
}

// IsManualCapabilityCase reports whether the case is part of Cockpit's manual comparison set.
func IsManualCapabilityCase(entry CapabilityCatalogCase) bool {
	return entry.Grader == "manual" || len(entry.Rules) == 0
}

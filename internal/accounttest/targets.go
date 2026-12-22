package accounttest

import (
	"sort"

	"github.com/bestruirui/octopus/internal/op"
)

// ListTargets returns every saved channel grant that the fingerprint form can test.
func ListTargets() TargetList {
	candidates := op.ChannelGrantCandidates()
	accounts := make([]AccountTarget, 0, len(candidates))
	seenModels := make(map[string]struct{})
	models := make([]string, 0)
	for _, candidate := range candidates {
		accounts = append(accounts, AccountTarget{
			ChannelID:   candidate.ChannelID,
			ChannelName: candidate.ChannelName,
			KeyName:     candidate.KeyName,
			Model:       candidate.ModelName,
			Protocols:   uint8(candidate.Protocols),
			Available:   candidate.Available,
		})
		if _, ok := seenModels[candidate.ModelName]; !ok {
			seenModels[candidate.ModelName] = struct{}{}
			models = append(models, candidate.ModelName)
		}
	}
	sort.Strings(models)
	return TargetList{Accounts: accounts, Models: models}
}

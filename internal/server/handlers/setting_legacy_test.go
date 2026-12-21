package handlers

import (
	"testing"

	"github.com/bestruirui/octopus/internal/model"
)

func TestDecodeDBDumpLegacyV1DirectAndEnvelope(t *testing.T) {
	legacy := `{
		"version": 1,
		"channels": [{
			"id": 1, "name": "legacy", "type": 0, "enabled": true,
			"base_urls": [{"url": "https://legacy.example.invalid/v1", "delay": 0}],
			"model": "gpt-legacy"
		}],
		"channel_keys": [{"id": 2, "channel_id": 1, "enabled": true, "channel_key": "sk-legacy"}],
		"groups": [{"id": 3, "name": "legacy-group", "mode": 3}],
		"group_items": [{"id": 4, "group_id": 3, "channel_id": 1, "model_name": "gpt-legacy", "priority": 1}]
	}`
	for _, tc := range []struct {
		name string
		body string
	}{
		{name: "direct", body: legacy},
		{name: "envelope", body: `{"code":200,"message":"success","data":` + legacy + `}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var dump model.DBDump
			if err := decodeDBDump([]byte(tc.body), &dump); err != nil {
				t.Fatalf("decodeDBDump failed: %v", err)
			}
			if dump.Version != 6 || len(dump.Channels) != 1 || len(dump.ChannelKeys) != 1 || len(dump.ChannelGrants) != 1 || len(dump.Groups) != 1 || len(dump.GroupItems) != 1 {
				t.Fatalf("unexpected converted dump: version=%d channels=%d keys=%d grants=%d groups=%d items=%d",
					dump.Version, len(dump.Channels), len(dump.ChannelKeys), len(dump.ChannelGrants), len(dump.Groups), len(dump.GroupItems))
			}
			if dump.Channels[0].Name != "legacy" || dump.Channels[0].BaseURL != "https://legacy.example.invalid" {
				t.Fatalf("unexpected converted channel: %+v", dump.Channels[0].ChannelConfig)
			}
		})
	}
}

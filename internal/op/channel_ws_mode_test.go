package op

import (
	"context"
	"testing"

	"github.com/bestruirui/octopus/internal/model"
)

func TestNormalizeChannelWSMode(t *testing.T) {
	for _, tc := range []struct {
		input string // 提交值。
		want  string // 规范化后的值。
	}{
		{input: "", want: model.ChannelWSModeAuto},
		{input: "  AUTO ", want: model.ChannelWSModeAuto},
		{input: " Off ", want: model.ChannelWSModeOff},
		{input: "off", want: model.ChannelWSModeOff},
	} {
		got, err := normalizeChannelConfig(model.ChannelConfig{Name: "ws-mode", BaseURL: "https://example.test", WSMode: tc.input})
		if err != nil {
			t.Fatalf("normalize ws mode %q: %v", tc.input, err)
		}
		if got.WSMode != tc.want {
			t.Fatalf("normalize ws mode %q = %q, want %q", tc.input, got.WSMode, tc.want)
		}
	}
	if _, err := normalizeChannelConfig(model.ChannelConfig{Name: "ws-mode", BaseURL: "https://example.test", WSMode: "sometimes"}); err == nil {
		t.Fatalf("invalid ws mode should be rejected")
	}
}

func TestChannelPersistsWSModeCreateAndUpdate(t *testing.T) {
	ensureChannelTestDB(t)
	ctx := context.Background()

	created, err := ChannelCreate(&model.ChannelDetail{
		ChannelConfig: model.ChannelConfig{
			Name:    "ws-mode-channel-create",
			Enabled: true,
			BaseURL: "https://ws-mode.example.test",
			WSMode:  model.ChannelWSModeOff,
		},
		Keys:   []model.ChannelKeyConfig{{Name: "default", Key: "secret", Enabled: true}},
		Models: []string{"gpt-5-ws"},
		Grants: []model.ChannelGrantConfig{{ModelName: "gpt-5-ws", KeyName: "default", Protocols: model.ProtocolOpenAIResponse}},
	}, ctx)
	if err != nil {
		t.Fatalf("ChannelCreate: %v", err)
	}
	if created.WSMode != model.ChannelWSModeOff {
		t.Fatalf("created ws_mode = %q, want off", created.WSMode)
	}

	// 更新时提交默认值以外的值并刷新缓存, 确认 ws_mode 在 ChannelUpdate 的 Select 列中。
	created.WSMode = " AUTO "
	if _, err := ChannelUpdate(created, ctx); err != nil {
		t.Fatalf("ChannelUpdate to auto: %v", err)
	}
	if err := InitCache(); err != nil {
		t.Fatalf("InitCache: %v", err)
	}
	reloaded, err := ChannelDetailGet(created.ID)
	if err != nil {
		t.Fatalf("ChannelDetailGet: %v", err)
	}
	if reloaded.WSMode != model.ChannelWSModeAuto {
		t.Fatalf("reloaded ws_mode = %q, want auto", reloaded.WSMode)
	}

	reloaded.WSMode = model.ChannelWSModeOff
	if _, err := ChannelUpdate(&reloaded, ctx); err != nil {
		t.Fatalf("ChannelUpdate to off: %v", err)
	}
	if err := InitCache(); err != nil {
		t.Fatalf("InitCache: %v", err)
	}
	final, err := ChannelDetailGet(created.ID)
	if err != nil {
		t.Fatalf("ChannelDetailGet final: %v", err)
	}
	if final.WSMode != model.ChannelWSModeOff {
		t.Fatalf("final ws_mode = %q, want off", final.WSMode)
	}
}

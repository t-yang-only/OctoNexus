package model

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func TestProtocolOpenAIImageBit(t *testing.T) {
	if ProtocolOpenAIImage != Protocol(1<<4) {
		t.Fatalf("ProtocolOpenAIImage=%d want %d", ProtocolOpenAIImage, Protocol(1<<4))
	}
	// 与既有协议位互斥且不冲突。
	other := ProtocolOpenAIChatCompletion | ProtocolOpenAIResponse | ProtocolAnthropicMessage
	if ProtocolOpenAIImage&other != 0 {
		t.Fatalf("image protocol bit collides with existing bits")
	}
}

func TestChannelConfigImagePathJSONAndDefaults(t *testing.T) {
	cfg := ChannelConfig{
		Name:                      "test",
		OpenAIImageGenerationPath: "/custom/generations",
		OpenAIImageEditPath:       "/custom/edits",
		OpenAIImageVariationPath:  "/custom/variations",
	}
	raw, err := json.Marshal(cfg)
	if err != nil {
		t.Fatalf("marshal channel config: %v", err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshal channel config: %v", err)
	}
	for _, key := range []string{
		"openai_image_generation_path",
		"openai_image_edit_path",
		"openai_image_variation_path",
	} {
		if _, ok := decoded[key]; !ok {
			t.Fatalf("channel config JSON missing %q: %s", key, string(raw))
		}
	}

	// JSON 字段名与结构体字段一一对应且默认路径写在 gorm tag 中, 供 AutoMigrate 给旧库补列默认值。
	expected := map[string]string{
		"OpenAIImageGenerationPath": "/v1/images/generations",
		"OpenAIImageEditPath":       "/v1/images/edits",
		"OpenAIImageVariationPath":  "/v1/images/variations",
	}
	typ := reflect.TypeOf(ChannelConfig{})
	for fieldName, defaultPath := range expected {
		field, ok := typ.FieldByName(fieldName)
		if !ok {
			t.Fatalf("missing field %s", fieldName)
		}
		if !strings.Contains(field.Tag.Get("gorm"), "default:"+defaultPath) {
			t.Fatalf("field %s gorm default tag=%q want default:%s", fieldName, field.Tag.Get("gorm"), defaultPath)
		}
		if field.Tag.Get("json") == "" {
			t.Fatalf("field %s missing json tag", fieldName)
		}
	}
}

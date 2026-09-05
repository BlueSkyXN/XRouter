package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

var cleanupCount int
var cleanupList []string
var cleanupMetrics raceMetrics

func BenchmarkCleanupControlList(b *testing.B) {
	list := make([]string, 32)
	for i := range list {
		list[i] = fmt.Sprintf(" target-%02d ", i/2)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		cleanupList = firstNonEmptyList([]string{" ", ""}, list, []string{"fallback"})
	}
}

func BenchmarkCleanupTokenCount(b *testing.B) {
	for _, sample := range []struct{ name, text string }{
		{"short_ascii", "A brief answer with several words."},
		{"long_ascii", strings.Repeat("A detailed response with code examples and explanations.\n", 512)},
		{"long_cjk", strings.Repeat("这是中日韩混合文本かなカナ한글。\n", 1024)},
		{"long_mixed", strings.Repeat("Architecture 架构\u2003code\t🙂\r\n", 1024)},
	} {
		b.Run(sample.name, func(b *testing.B) {
			b.ReportAllocs()
			b.SetBytes(int64(len(sample.text)))
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				cleanupCount = approxTokenCount(sample.text)
			}
		})
	}
}

func BenchmarkCleanupRaceMetrics(b *testing.B) {
	for _, sample := range []struct {
		name        string
		annotations int
		fallback    bool
	}{
		{"standard_small", 0, false},
		{"standard_annotations", 256, false},
		{"fallback_annotations", 256, true},
	} {
		b.Run(sample.name, func(b *testing.B) {
			annotations := make([]any, sample.annotations)
			for i := range annotations {
				annotations[i] = map[string]any{"type": "annotation", "text": "source context", "span": map[string]any{"start": i, "end": i + 8}}
			}
			body := map[string]any{
				"choices": []any{map[string]any{"finish_reason": "stop", "message": map[string]any{"role": "assistant", "content": "An example answer.", "annotations": annotations}}},
				"usage":   map[string]any{"completion_tokens": 20, "total_tokens": 80, "completion_tokens_details": map[string]any{"reasoning_tokens": 12}},
			}
			if sample.fallback {
				body["usage"] = map[string]any{"completion_tokens": 20, "total_tokens": 80}
				body["provider_metadata"] = map[string]any{"Reasoning_Output_Tokens": 12}
			}
			raw, err := json.Marshal(body)
			if err != nil {
				b.Fatal(err)
			}
			result := UpstreamResult{Status: 200, Body: raw}
			cfg := RaceConfig{MinVisibleTokens: 1}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				cleanupMetrics = metricsFromResult(result, cfg)
			}
		})
	}
}

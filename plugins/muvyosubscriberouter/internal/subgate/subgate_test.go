package subgate

import (
	"context"
	"slices"
	"testing"
	"time"
)

func TestEvaluateSubtitleGatePolicies(t *testing.T) {
	targets := []ProbeTarget{
		{Name: "S01E01.mkv", Episode: 1, ProbeURL: "http://mv3.local/redirect?path=/a&pickcode=pc1"},
	}

	t.Run("auto passes with embedded chinese subtitle", func(t *testing.T) {
		res := Evaluate(context.Background(), targets, Options{
			Policy: "auto",
			ProbeRunner: func(_ context.Context, _, _ string, _ time.Duration) ProbeOutput {
				return ProbeOutput{
					OK:              true,
					AudioStreams:    []Stream{{Language: "eng"}},
					SubtitleStreams: []Stream{{Language: "chi", Title: "简体中文"}},
				}
			},
		})
		if !res.OK || res.PassedCount != 1 {
			t.Fatalf("expected PASS, got %+v", res)
		}
	})

	t.Run("auto exempts chinese audio without chinese subtitle", func(t *testing.T) {
		res := Evaluate(context.Background(), targets, Options{
			Policy: "auto",
			ProbeRunner: func(_ context.Context, _, _ string, _ time.Duration) ProbeOutput {
				return ProbeOutput{
					OK:           true,
					AudioStreams: []Stream{{Language: "zh", Title: "国语"}},
				}
			},
		})
		if !res.OK || res.ExemptChineseAudioCount != 1 {
			t.Fatalf("expected auto exempt PASS, got %+v", res)
		}
	})

	t.Run("auto rejects foreign audio without chinese subtitle", func(t *testing.T) {
		res := Evaluate(context.Background(), targets, Options{
			Policy: "auto",
			ProbeRunner: func(_ context.Context, _, _ string, _ time.Duration) ProbeOutput {
				return ProbeOutput{
					OK:              true,
					AudioStreams:    []Stream{{Language: "jpn"}},
					SubtitleStreams: []Stream{{Language: "eng"}},
				}
			},
		})
		if res.OK || !slices.Contains(res.Blockers, "embedded_chinese_subtitle_missing") {
			t.Fatalf("expected embedded_chinese_subtitle_missing, got %+v", res)
		}
	})

	t.Run("required rejects chinese audio without embedded chinese subtitle", func(t *testing.T) {
		res := Evaluate(context.Background(), targets, Options{
			Policy: "required",
			ProbeRunner: func(_ context.Context, _, _ string, _ time.Duration) ProbeOutput {
				return ProbeOutput{
					OK:           true,
					AudioStreams: []Stream{{Language: "chi", Title: "国语"}},
				}
			},
		})
		if res.OK || !slices.Contains(res.Blockers, "embedded_chinese_subtitle_missing") {
			t.Fatalf("expected required policy block, got %+v", res)
		}
	})

	t.Run("missing ffprobe binary blocks", func(t *testing.T) {
		t.Setenv("MP_PLUGIN_BIN_FFPROBE", "")
		t.Setenv("PATH", "")
		res := Evaluate(context.Background(), targets, Options{
			Policy:      "auto",
			ProbeBinary: "/nonexistent/path/to/ffprobe_missing_bin",
		})
		if res.OK || !slices.Contains(res.Blockers, "ffprobe_missing") {
			t.Fatalf("expected ffprobe_missing, got %+v", res)
		}
	})
}

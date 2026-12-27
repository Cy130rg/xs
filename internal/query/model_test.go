package query

import "testing"

func TestNormalizeModel(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  string
	}{
		// Anthropic / Claude
		{name: "claude dashed version", input: "claude-opus-5-6", want: "claude opus 5.6"},
		{name: "claude compact date", input: "claude-opus-5-20260101", want: "claude opus 5"},
		{name: "claude bracket suffix", input: "claude-opus-5-6[1m]", want: "claude opus 5.6"},
		{name: "claude title case dotted", input: "Claude Opus 5.6", want: "claude opus 5.6"},
		{name: "claude version and compact date", input: "claude-opus-5-6-20260301", want: "claude opus 5.6"},
		{name: "claude sonnet 3 5 compact date", input: "claude-3-5-sonnet-20241022", want: "claude 3.5 sonnet"},
		{name: "claude slash and at date", input: "anthropic/claude-opus-5-6@20260301", want: "anthropic claude opus 5.6"},
		{name: "claude dot between letters", input: "anthropic.claude-3-7-sonnet-20250219", want: "anthropic claude 3.7 sonnet"},
		{name: "claude multiple trailing brackets", input: "claude-opus-5-6[1m][fast]", want: "claude opus 5.6"},
		{name: "opus space version", input: "opus 5.6", want: "opus 5.6"},
		{name: "opus split version digits", input: "opus 5 6", want: "opus 5.6"},
		{name: "opus single digit dashed", input: "opus-5", want: "opus 5"},

		// OpenAI / GPT
		{name: "gpt dotted codex", input: "gpt-5.1-codex", want: "gpt 5.1 codex"},
		{name: "gpt 4o dashed date", input: "gpt-4o-2024-08-06", want: "gpt 4o"},
		{name: "gpt slash mini dashed date", input: "openai/gpt-4.1-mini-2025-04-14", want: "openai gpt 4.1 mini"},
		{name: "gpt four digit suffix kept", input: "gpt-4-0613", want: "gpt 4 0613"},

		// Google / Gemini
		{name: "gemini dotted pro", input: "gemini-2.5-pro", want: "gemini 2.5 pro"},
		{name: "gemini underscores and latest", input: "gemini_2.5_flash_latest", want: "gemini 2.5 flash"},
		{name: "gemini slash and latest", input: "google/gemini-2.5-pro-latest", want: "google gemini 2.5 pro"},

		// Meta / Llama
		{name: "llama colon tag", input: "llama3.1:8b", want: "llama3.1 8b"},
		{name: "llama slash dashed version", input: "meta-llama/llama-3-1-70b-instruct", want: "meta llama llama 3.1 70b instruct"},
		{name: "llama latest tag", input: "llama3.1:latest", want: "llama3.1"},

		// Edge cases
		{name: "leading latest kept", input: "latest-model", want: "latest model"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := NormalizeModel(tc.input)
			if err != nil {
				t.Fatalf("NormalizeModel(%q) unexpected error: %v", tc.input, err)
			}
			if got != tc.want {
				t.Errorf("NormalizeModel(%q) = %q, want %q", tc.input, got, tc.want)
			}
			again, err := NormalizeModel(got)
			if err != nil {
				t.Fatalf("NormalizeModel(%q) second pass unexpected error: %v", got, err)
			}
			if again != got {
				t.Errorf("NormalizeModel(%q) not idempotent: second pass = %q, want %q", tc.input, again, got)
			}
		})
	}
}

func TestNormalizeModelErrors(t *testing.T) {
	inputs := []string{
		"",
		"   \t\n ",
		"---_/:@",
		"[1m]",
		"20260101",
		"2024-08-06",
		"latest",
		"2024-08-06-latest[1m]",
		"...",
	}
	for _, input := range inputs {
		t.Run(input, func(t *testing.T) {
			got, err := NormalizeModel(input)
			if err == nil {
				t.Fatalf("NormalizeModel(%q) = %q, want error", input, got)
			}
			if got != "" {
				t.Errorf("NormalizeModel(%q) returned %q alongside error %v, want empty string", input, got, err)
			}
		})
	}
}

func TestMatchModel(t *testing.T) {
	t.Run("examples", func(t *testing.T) {
		tests := []struct {
			filter string
			model  string
			want   bool
		}{
			{filter: "opus", model: "claude-opus-5-6", want: true},
			{filter: "opus", model: "claude-opus-5-20260101", want: true},
			{filter: "opus 5", model: "claude-opus-5-20260101", want: true},
			{filter: "opus 5", model: "claude-opus-5-6", want: false},
			{filter: "5.6", model: "claude-opus-5-6", want: true},
			{filter: "5.6", model: "claude-opus-5-6[1m]", want: true},
			{filter: "opus 5.6", model: "claude-opus-5-6-20260301", want: true},
			{filter: "opus 5.6", model: "Claude Opus 5.6", want: true},
			{filter: "claude 5.6", model: "claude-opus-5-6", want: false},
		}
		for _, tc := range tests {
			if got := MatchModel(tc.filter, tc.model); got != tc.want {
				t.Errorf("MatchModel(%q, %q) = %v, want %v", tc.filter, tc.model, got, tc.want)
			}
		}
	})

	t.Run("unusable_inputs", func(t *testing.T) {
		unusable := []string{"", "[1m]", "20260101", "2024-08-06", "latest"}
		for _, bad := range unusable {
			if MatchModel(bad, "claude-opus-5-6") {
				t.Errorf("MatchModel(%q, valid) = true, want false", bad)
			}
			if MatchModel("opus", bad) {
				t.Errorf("MatchModel(valid, %q) = true, want false", bad)
			}
		}
	})

	t.Run("matrix", func(t *testing.T) {
		models := []string{
			"claude-opus-5-20260101",
			"claude-opus-5-5",
			"claude-opus-5-6[1m]",
			"claude-sonnet-5-6-20260301",
			"gpt-5.1-codex",
		}
		cases := []struct {
			filter string
			want   [5]bool
		}{
			{filter: "opus-5", want: [5]bool{true, false, false, false, false}},
			{filter: "opus 5", want: [5]bool{true, false, false, false, false}},
			{filter: "opus 5.5", want: [5]bool{false, true, false, false, false}},
			{filter: "OPUS", want: [5]bool{true, true, true, false, false}},
			{filter: "sonnet 5.6", want: [5]bool{false, false, false, true, false}},
			{filter: "pus", want: [5]bool{false, false, false, false, false}},
		}
		for _, tc := range cases {
			for i, model := range models {
				if got := MatchModel(tc.filter, model); got != tc.want[i] {
					t.Errorf("MatchModel(%q, %q) = %v, want %v", tc.filter, model, got, tc.want[i])
				}
			}
		}
	})
}

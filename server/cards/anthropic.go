package cards

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/anthropics/anthropic-sdk-go/v2"
	"github.com/anthropics/anthropic-sdk-go/v2/option"
)

// DefaultModel is used when ANTHROPIC_MODEL is not set.
const DefaultModel = "claude-sonnet-5-5"

// Claude implements both CandidateGenerator and ImageVerifier.
type Claude struct {
	client anthropic.Client
	model  string
}

func NewClaude(apiKey, model string, opts ...option.RequestOption) *Claude {
	if model == "" {
		model = DefaultModel
	}
	opts = append([]option.RequestOption{option.WithAPIKey(apiKey)}, opts...)
	return &Claude{client: anthropic.NewClient(opts...), model: model}
}

var candidateSchema = map[string]any{
	"type": "object",
	"properties": map[string]any{
		"candidates": map[string]any{
			"type": "array",
			"items": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"name":               map[string]any{"type": "string", "description": "Canonical name, as it would be titled on Wikipedia."},
					"short_description":  map[string]any{"type": "string", "description": "One short sentence identifying it."},
					"image_search_query": map[string]any{"type": "string", "description": "A precise search query that finds a picture of exactly this, e.g. 'Mercury planet' not 'Mercury'."},
					"fame":               map[string]any{"type": "integer", "description": "How widely known: 5 = almost everyone knows it, 1 = only enthusiasts."},
					"aliases":            map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Other names a player might guess (nicknames, surnames, short forms)."},
					"fandom_wiki":        map[string]any{"type": "string", "description": "Subdomain of the Fandom wiki that covers it (e.g. 'minecraft' for minecraft.fandom.com), or empty string if none."},
				},
				"required":             []string{"name", "short_description", "image_search_query", "fame", "aliases", "fandom_wiki"},
				"additionalProperties": false,
			},
		},
	},
	"required":             []string{"candidates"},
	"additionalProperties": false,
}

const candidateSystem = `You write cards for a "Who Am I?" party game (like Hedbanz). Each player gets a hidden card showing a person or thing and must work it out by asking yes/no questions.

Good cards are specific, recognizable entities that a photo or picture can show: real or fictional people, characters, animals, objects, places, foods, items. Avoid abstract concepts, near-duplicates of each other, and anything a group of friends would find hurtful.`

// Candidates asks Claude for n candidates about topic.
func (c *Claude) Candidates(ctx context.Context, topic string, n int, d Difficulty, exclude []string) ([]Candidate, error) {
	var b strings.Builder
	fmt.Fprintf(&b, "Topic: %s\n\n", topic)
	fmt.Fprintf(&b, "Give %d distinct candidates for this topic. ", n)
	switch d {
	case Easy:
		b.WriteString("The group wants an easy game, so most candidates should be very well known (fame 4-5), with a few fame 3.")
	case Hard:
		b.WriteString("The group wants a hard game: include a spread of fame levels with plenty of fame 2-3 picks, but every candidate must still be guessable by a fan of the topic.")
	default:
		b.WriteString("Use a spread of fame levels, mostly 3-5.")
	}
	b.WriteString(" Rate fame honestly for a general audience of friends.")
	if len(exclude) > 0 {
		fmt.Fprintf(&b, "\n\nDo not include any of these (already used): %s", strings.Join(exclude, "; "))
	}

	resp, err := c.client.Beta.Messages.New(ctx, c.withFallback(anthropic.BetaMessageNewParams{
		Model:     c.model,
		MaxTokens: 16000,
		System:    []anthropic.BetaTextBlockParam{{Text: candidateSystem}},
		Messages:  []anthropic.BetaMessageParam{anthropic.NewBetaUserMessage(anthropic.NewBetaTextBlock(b.String()))},
		OutputConfig: anthropic.BetaOutputConfigParam{
			Effort: anthropic.BetaOutputConfigEffortMedium,
			Format: anthropic.BetaJSONOutputFormatParam{Schema: candidateSchema},
		},
	}))
	if err != nil {
		return nil, fmt.Errorf("claude: %w", err)
	}
	text, err := finalText(resp)
	if err != nil {
		return nil, err
	}
	var out struct {
		Candidates []Candidate `json:"candidates"`
	}
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		return nil, fmt.Errorf("claude: bad JSON: %w", err)
	}
	for i := range out.Candidates {
		f := out.Candidates[i].Fame
		out.Candidates[i].Fame = max(1, min(5, f))
	}
	return out.Candidates, nil
}

var verifySchema = map[string]any{
	"type": "object",
	"properties": map[string]any{
		"matches": map[string]any{"type": "boolean"},
		"reason":  map[string]any{"type": "string"},
	},
	"required":             []string{"matches", "reason"},
	"additionalProperties": false,
}

// Verify asks Claude whether img plausibly shows the candidate.
func (c *Claude) Verify(ctx context.Context, img Image, cand Candidate) (bool, error) {
	prompt := fmt.Sprintf(`This image is meant to go on a party-game card for: %q (%s).
Does it clearly show that (a photo, artwork, logo or in-game render all count)? Answer matches=false if it shows something else, is mostly text, is a generic icon, or is unrecognizable.`, cand.Name, cand.ShortDescription)
	resp, err := c.client.Beta.Messages.New(ctx, c.withFallback(anthropic.BetaMessageNewParams{
		Model:     c.model,
		MaxTokens: 4000,
		Messages: []anthropic.BetaMessageParam{anthropic.NewBetaUserMessage(
			anthropic.NewBetaImageBlock(anthropic.BetaURLImageSourceParam{URL: img.URL}),
			anthropic.NewBetaTextBlock(prompt),
		)},
		OutputConfig: anthropic.BetaOutputConfigParam{
			Effort: anthropic.BetaOutputConfigEffortLow,
			Format: anthropic.BetaJSONOutputFormatParam{Schema: verifySchema},
		},
	}))
	if err != nil {
		return false, fmt.Errorf("claude vision: %w", err)
	}
	text, err := finalText(resp)
	if err != nil {
		return false, err
	}
	var out struct {
		Matches bool `json:"matches"`
	}
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		return false, fmt.Errorf("claude vision: bad JSON: %w", err)
	}
	return out.Matches, nil
}

// withFallback lets the API re-serve a request that a safety classifier
// declines on a fallback model instead of failing the round. Haiku models
// have no server-side fallback.
func (c *Claude) withFallback(p anthropic.BetaMessageNewParams) anthropic.BetaMessageNewParams {
	if strings.HasPrefix(c.model, "claude-haiku") {
		return p
	}
	p.Betas = []anthropic.AnthropicBeta{anthropic.AnthropicBetaServerSideFallback2026_07_01}
	p.Fallbacks = anthropic.BetaFallbacksParamOfDefault()
	return p
}

func finalText(resp *anthropic.BetaMessage) (string, error) {
	switch resp.StopReason {
	case anthropic.BetaStopReasonRefusal:
		return "", errors.New("claude declined this topic; try another")
	case anthropic.BetaStopReasonMaxTokens:
		return "", errors.New("claude: response was cut off (max_tokens)")
	}
	for _, block := range resp.Content {
		if t, ok := block.AsAny().(anthropic.BetaTextBlock); ok {
			return t.Text, nil
		}
	}
	return "", errors.New("claude: no text in response")
}

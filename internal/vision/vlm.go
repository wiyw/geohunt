package vision

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
)

// Analysis is the strict JSON schema geohunt asks every vision model for.
type Analysis struct {
	Description     string   `json:"description"`
	VisibleText     []string `json:"visible_text"`
	Landmarks       []string `json:"landmarks"`
	CountryGuess    string   `json:"country_guess"`
	CountryCode     string   `json:"country_code"`
	CityGuess       string   `json:"city_guess"`
	SpecificPlace   string   `json:"specific_place"`
	CandidatePlaces []string `json:"candidate_places"`
	DrivingSide     string   `json:"driving_side"`
	ShadowDirection string   `json:"shadow_direction"`
	SunElevation    string   `json:"sun_elevation"`
	Clues           []string `json:"clues"`
	SearchQueries   []string `json:"search_queries"`
	Raw             string   `json:"raw,omitempty"`
}

// Stats reports generation throughput.
type Stats struct {
	EvalCount       int
	EvalDuration    time.Duration
	TokensPerSecond float64
}

// Client talks to an Ollama server or an OpenAI-compatible one (LM Studio,
// llama.cpp, vLLM, or a remote Ollama host over LAN/Tailscale).
type Client struct {
	Host  string
	Model string
	HTTP  *http.Client
	style string // "ollama" or "openai", learned by Ping
}

// New builds a client. An empty host means a local Ollama.
func New(host, model string) *Client {
	host = strings.TrimRight(strings.TrimSpace(host), "/")
	if host == "" {
		host = "http://127.0.0.1:11434"
	}
	if !strings.HasPrefix(host, "http://") && !strings.HasPrefix(host, "https://") {
		host = "http://" + host
	}
	return &Client{
		Host:  host,
		Model: model,
		HTTP:  &http.Client{Timeout: 5 * time.Minute},
	}
}

func (c *Client) openAICompat() bool {
	if c.style != "" {
		return c.style == "openai"
	}
	return strings.HasSuffix(c.Host, "/v1") || strings.Contains(c.Host, ":1234")
}

// Ping checks that the server answers, learning whether it speaks Ollama or
// the OpenAI-compatible API (LM Studio, llama.cpp, vLLM, ...).
func (c *Client) Ping(ctx context.Context) error {
	if c.style != "" {
		return c.pingURL(ctx, c.styleEndpoint())
	}
	base := strings.TrimSuffix(c.Host, "/v1")
	var firstErr error
	if err := c.pingURL(ctx, c.Host+"/api/tags"); err == nil {
		c.style = "ollama"
		return nil
	} else if firstErr == nil {
		firstErr = err
	}
	if err := c.pingURL(ctx, base+"/v1/models"); err == nil {
		c.style = "openai"
		return nil
	}
	if firstErr == nil {
		firstErr = errors.New("no Ollama or OpenAI-compatible endpoint answered")
	}
	return firstErr
}

func (c *Client) styleEndpoint() string {
	if c.style == "openai" {
		return strings.TrimSuffix(c.Host, "/v1") + "/v1/models"
	}
	return c.Host + "/api/tags"
}

func (c *Client) pingURL(ctx context.Context, endpoint string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return err
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	if resp.StatusCode >= 400 {
		return fmt.Errorf("%s returned %s", endpoint, resp.Status)
	}
	return nil
}

// Generate sends a prompt (and optional image) and returns the raw answer.
func (c *Client) Generate(ctx context.Context, prompt, imagePath string) (string, Stats, error) {
	var b64 string
	if imagePath != "" {
		data, err := os.ReadFile(imagePath)
		if err != nil {
			return "", Stats{}, err
		}
		b64 = base64.StdEncoding.EncodeToString(data)
	}
	if c.openAICompat() {
		return c.generateOpenAI(ctx, prompt, b64)
	}
	return c.generateOllama(ctx, prompt, b64)
}

func (c *Client) generateOllama(ctx context.Context, prompt, b64 string) (string, Stats, error) {
	payload := map[string]any{
		"model":  c.Model,
		"prompt": prompt,
		"stream": false,
		"format": "json",
		"options": map[string]any{
			"temperature": 0.2,
			"num_predict": 1024,
		},
	}
	if b64 != "" {
		payload["images"] = []string{b64}
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return "", Stats{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.Host+"/api/generate", bytes.NewReader(body))
	if err != nil {
		return "", Stats{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return "", Stats{}, err
	}
	defer resp.Body.Close()
	var out struct {
		Response     string `json:"response"`
		Error        string `json:"error"`
		EvalCount    int    `json:"eval_count"`
		EvalDuration int64  `json:"eval_duration"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(&out); err != nil {
		return "", Stats{}, fmt.Errorf("decoding Ollama response: %w", err)
	}
	if out.Error != "" {
		return "", Stats{}, errors.New(out.Error)
	}
	stats := Stats{EvalCount: out.EvalCount, EvalDuration: time.Duration(out.EvalDuration)}
	if out.EvalDuration > 0 {
		stats.TokensPerSecond = float64(out.EvalCount) / (float64(out.EvalDuration) / 1e9)
	}
	return out.Response, stats, nil
}

func (c *Client) generateOpenAI(ctx context.Context, prompt, b64 string) (string, Stats, error) {
	content := []any{
		map[string]any{"type": "text", "text": prompt},
	}
	if b64 != "" {
		content = append(content, map[string]any{
			"type": "image_url",
			"image_url": map[string]any{
				"url": "data:image/jpeg;base64," + b64,
			},
		})
	}
	payload := map[string]any{
		"model": c.Model,
		"messages": []any{
			map[string]any{"role": "user", "content": content},
		},
		"temperature": 0.2,
		"max_tokens":  1024,
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return "", Stats{}, err
	}
	endpoint := c.Host
	if !strings.HasSuffix(endpoint, "/v1") {
		endpoint += "/v1"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		return "", Stats{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return "", Stats{}, err
	}
	defer resp.Body.Close()
	var out struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
		Usage struct {
			CompletionTokens int `json:"completion_tokens"`
		} `json:"usage"`
		Error any `json:"error"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(&out); err != nil {
		return "", Stats{}, fmt.Errorf("decoding OpenAI-compatible response: %w", err)
	}
	if out.Error != nil {
		return "", Stats{}, fmt.Errorf("vision server error: %v", out.Error)
	}
	if len(out.Choices) == 0 {
		return "", Stats{}, errors.New("vision server returned no choices")
	}
	return out.Choices[0].Message.Content, Stats{EvalCount: out.Usage.CompletionTokens}, nil
}

// Analyze runs one frame through the model and parses the JSON answer.
func (c *Client) Analyze(ctx context.Context, imagePath, extraContext string) (Analysis, Stats, error) {
	raw, stats, err := c.Generate(ctx, Prompt(extraContext), imagePath)
	if err != nil {
		return Analysis{}, stats, err
	}
	a := ParseAnalysis(raw)
	a.Raw = raw
	return a, stats, nil
}

// Prompt is the geolocation analyst instruction with a strict JSON schema.
func Prompt(extraContext string) string {
	var b strings.Builder
	b.WriteString(`You are a professional geolocation analyst examining one frame of an image or video.
Work from hard evidence to soft evidence: written text and language first (signs, plates,
phone formats, domains, currency), then infrastructure (road markings, bollards, guardrails,
utility poles, traffic lights, plate shapes, driving side), then architecture, vegetation,
terrain and climate, then people, vehicles, brands and shop chains.

Respond with ONLY a JSON object with exactly these keys:
{
  "description": "short factual description of the scene",
  "visible_text": ["every readable word or sign, verbatim"],
  "landmarks": ["named landmarks, chains, monuments or distinctive places"],
  "country_guess": "most likely country name",
  "country_code": "ISO 3166-1 alpha-2 code of that country, uppercase",
  "city_guess": "most likely city or region, or empty string",
  "specific_place": "a named street, square, station or landmark if visible, else empty",
  "candidate_places": ["up to 3 specific places that could be this scene, each \"Place, City, Country\", most likely first"],
  "driving_side": "left or right when vehicles or road layout make it clear, else empty",
  "shadow_direction": "compass direction the shadows point (north, south-east, ...), or empty",
  "sun_elevation": "low, medium or high from shadow length, or empty",
  "clues": ["specific clues and what they imply"],
  "search_queries": ["2-5 web/OSM search queries that could locate this place"]
}
Clues should read like "observation => what it implies". Search queries should be
specific enough to find on a map, e.g. "church square, Sintra, Portugal".
Do not invent text that is not visible, and leave a field empty rather than guessing
when the evidence is weak. Use empty arrays when unsure.`)
	if extraContext != "" {
		b.WriteString("\n\nAdditional context extracted on this machine:\n")
		b.WriteString(extraContext)
	}
	return b.String()
}

// Rank asks the model to order candidate places by plausibility, using the
// image and the scene analysis. The reply's numbers are 1-based; the returned
// indices are 0-based.
func (c *Client) Rank(ctx context.Context, imagePath, scene string, candidates []string) ([]int, string, error) {
	if len(candidates) < 2 {
		return nil, "", nil
	}
	var b strings.Builder
	b.WriteString(`You are the final judge in a geolocation investigation. The scene analysis and candidate places are below.
Decide which candidates are plausible for this image. Respond with ONLY this JSON:
{"ranking": [candidate numbers, best first, every number once], "reason": "one short sentence"}

Scene: `)
	b.WriteString(scene)
	b.WriteString("\nCandidates:\n")
	for i, candidate := range candidates {
		fmt.Fprintf(&b, "%d. %s\n", i+1, candidate)
	}
	raw, _, err := c.Generate(ctx, b.String(), imagePath)
	if err != nil {
		return nil, "", err
	}
	start := strings.Index(raw, "{")
	end := strings.LastIndex(raw, "}")
	if start < 0 || end <= start {
		return nil, "", errors.New("the model did not return a ranking")
	}
	var reply struct {
		Ranking []int  `json:"ranking"`
		Reason  string `json:"reason"`
	}
	if err := json.Unmarshal([]byte(raw[start:end+1]), &reply); err != nil {
		return nil, "", err
	}
	seen := map[int]bool{}
	var ranking []int
	for _, number := range reply.Ranking {
		index := number - 1
		if index < 0 || index >= len(candidates) || seen[index] {
			continue
		}
		seen[index] = true
		ranking = append(ranking, index)
	}
	if len(ranking) == 0 {
		return nil, "", errors.New("the model returned an empty ranking")
	}
	return ranking, strings.TrimSpace(reply.Reason), nil
}

// ParseAnalysis extracts the JSON object from a model answer, tolerating
// markdown fences and prose around it.
func ParseAnalysis(raw string) Analysis {
	s := strings.TrimSpace(raw)
	if strings.HasPrefix(s, "```") {
		if i := strings.Index(s, "\n"); i >= 0 {
			s = s[i+1:]
		}
		s = strings.TrimSuffix(strings.TrimSpace(s), "```")
	}
	start := strings.Index(s, "{")
	end := strings.LastIndex(s, "}")
	var a Analysis
	if start >= 0 && end > start {
		if json.Unmarshal([]byte(s[start:end+1]), &a) == nil {
			return a
		}
	}
	a.Description = strings.TrimSpace(raw)
	return a
}

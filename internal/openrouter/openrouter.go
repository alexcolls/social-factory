// Package openrouter asks a model on OpenRouter for a reply that matches a JSON schema.
package openrouter

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/alexcolls/the-social-factory/internal/httpx"
)

type Client struct{ URL, Key string }

// JSON asks model for a reply that matches schema and decodes it into out.
func (c *Client) JSON(ctx context.Context, model, system, user, name string, schema, out any) error {
	req := map[string]any{
		"model": model,
		"messages": []map[string]string{
			{"role": "system", "content": system},
			{"role": "user", "content": user},
		},
		"response_format": map[string]any{
			"type":        "json_schema",
			"json_schema": map[string]any{"name": name, "strict": true, "schema": schema},
		},
	}
	var resp struct {
		Choices []struct {
			Message struct{ Content string } `json:"message"`
		} `json:"choices"`
		Error *struct{ Message string } `json:"error"`
	}
	if _, err := httpx.Call(ctx, "POST", c.URL+"/chat/completions", httpx.Bearer(c.Key), req, &resp); err != nil {
		return err
	}
	if resp.Error != nil {
		return errors.New("openrouter: " + resp.Error.Message)
	}
	if len(resp.Choices) == 0 {
		return errors.New("openrouter: no choices")
	}
	// Some models wrap JSON in a code fence even with a schema.
	content := strings.TrimSpace(resp.Choices[0].Message.Content)
	content = strings.TrimPrefix(strings.TrimPrefix(content, "```json"), "```")
	content = strings.TrimSuffix(content, "```")
	if err := json.Unmarshal([]byte(content), out); err != nil {
		return fmt.Errorf("openrouter: bad JSON from %s: %w", model, err)
	}
	return nil
}

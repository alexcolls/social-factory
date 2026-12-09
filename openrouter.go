package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

type OpenRouter struct{ URL, Key string }

// JSON asks model for a reply that matches schema and decodes it into out.
func (o *OpenRouter) JSON(ctx context.Context, model, system, user, name string, schema, out any) error {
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
	if _, err := call(ctx, "POST", o.URL+"/chat/completions", bearer(o.Key), req, &resp); err != nil {
		return err
	}
	if resp.Error != nil {
		return errors.New("openrouter: " + resp.Error.Message)
	}
	if len(resp.Choices) == 0 {
		return errors.New("openrouter: no choices")
	}
	// Some models wrap JSON in a code fence even with a schema.
	c := strings.TrimSpace(resp.Choices[0].Message.Content)
	c = strings.TrimPrefix(strings.TrimPrefix(c, "```json"), "```")
	c = strings.TrimSuffix(c, "```")
	if err := json.Unmarshal([]byte(c), out); err != nil {
		return fmt.Errorf("openrouter: bad JSON from %s: %w", model, err)
	}
	return nil
}

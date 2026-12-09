package studio

import (
	"fmt"
	"strings"

	"github.com/alexcolls/the-social-factory/internal/store"
)

// Every LLM instruction the studio sends lives in this file, so tuning the agent means editing one place.

type idea struct {
	Hook        string   `json:"hook"`
	VideoPrompt string   `json:"video_prompt"`
	Caption     string   `json:"caption"`
	Hashtags    []string `json:"hashtags"`
}

var ideasSchema = map[string]any{
	"type": "object",
	"properties": map[string]any{
		"ideas": map[string]any{
			"type": "array",
			"items": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"hook":         map[string]any{"type": "string"},
					"video_prompt": map[string]any{"type": "string"},
					"caption":      map[string]any{"type": "string"},
					"hashtags":     map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
				},
				"required":             []string{"hook", "video_prompt", "caption", "hashtags"},
				"additionalProperties": false,
			},
		},
	},
	"required":             []string{"ideas"},
	"additionalProperties": false,
}

const ideateSystem = `You plan short vertical (9:16) video clips for one social media account.
Each idea has: a hook (what grabs attention in the first second), a video_prompt for a text-to-video model
(concrete visuals, camera, lighting, motion, style; no on-screen text, no real people's likenesses, no logos),
a caption in the account's voice, and 3-6 hashtags without spaces.
Learn from the owner's past decisions: repeat what they approved, avoid what they rejected and why.
When posting results are given, lean toward what the audience responded to, within what the owner approves.`

const notesSystem = `You maintain short style notes for an AI that plans video clips for one social media account.
Rewrite the notes using the owner's latest approve/reject decisions and, when given, how posted clips performed:
keep what still holds, add new lessons, drop what the evidence contradicts. The owner's taste comes first. Max 12 bullet points, concrete and actionable.`

const replySystem = `You draft a reply to a comment on a social media post, in the account's voice.
Be brief (1-2 sentences), friendly and specific to the comment. Never claim to be human or argue.
If the comment is spam, abusive or needs no answer, return an empty reply.`

// stringSchema is an object with one required string field.
func stringSchema(field string) map[string]any {
	return map[string]any{"type": "object", "properties": map[string]any{field: map[string]any{"type": "string"}},
		"required": []string{field}, "additionalProperties": false}
}

func profile(acc store.Account) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Account: %s\nNiche: %s\nVoice: %s\nAudience: %s\nAvoid: %s\n", acc.Name, acc.Niche, acc.Voice, acc.Audience, acc.Avoid)
	if acc.StyleNotes != "" {
		fmt.Fprintf(&b, "\nStyle notes learned from the owner's reviews:\n%s\n", acc.StyleNotes)
	}
	return b.String()
}

func ideationPrompt(acc store.Account, approved, rejected []store.Clip, performance string, n int) string {
	var b strings.Builder
	b.WriteString(profile(acc))
	if len(approved) > 0 {
		b.WriteString("\nRecently APPROVED by the owner:\n")
		for _, c := range approved {
			fmt.Fprintf(&b, "- prompt: %q caption: %q\n", c.VideoPrompt, c.Caption)
		}
	}
	if len(rejected) > 0 {
		b.WriteString("\nRecently REJECTED by the owner:\n")
		for _, c := range rejected {
			fmt.Fprintf(&b, "- prompt: %q caption: %q reason: %q tags: %q\n", c.VideoPrompt, c.Caption, c.Reason, c.Tags)
		}
	}
	b.WriteString(performance)
	fmt.Fprintf(&b, "\nPlan %d new, varied clip ideas.", n)
	return b.String()
}

func notesPrompt(acc store.Account, recent []store.Clip, performance string) string {
	var b strings.Builder
	b.WriteString(profile(acc))
	b.WriteString("\nNew decisions:\n")
	for _, c := range recent {
		fmt.Fprintf(&b, "- %s: prompt %q caption %q", strings.ToUpper(c.Status), c.VideoPrompt, c.Caption)
		if c.Status == "rejected" {
			fmt.Fprintf(&b, " reason %q tags %q", c.Reason, c.Tags)
		}
		b.WriteString("\n")
	}
	b.WriteString(performance)
	return b.String()
}

func perfSection(top, bottom []Perf) string {
	if len(top) == 0 {
		return ""
	}
	var b strings.Builder
	line := func(p Perf) {
		fmt.Fprintf(&b, "- prompt: %q caption: %q (likes %d, replies %d", p.VideoPrompt, p.Caption, p.Likes, p.Replies)
		if p.Views > 0 {
			fmt.Fprintf(&b, ", views %d", p.Views)
		}
		b.WriteString(")\n")
	}
	b.WriteString("\nBEST performing posted clips (the audience liked these most):\n")
	for _, p := range top {
		line(p)
	}
	b.WriteString("\nWORST performing posted clips:\n")
	for _, p := range bottom {
		line(p)
	}
	return b.String()
}

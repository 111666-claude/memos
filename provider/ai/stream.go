package ai

import (
	"context"

	"github.com/openai/openai-go/v3"
	"github.com/pkg/errors"
)

// StreamChatCompletion runs a streaming Chat Completions call against an
// OpenAI-protocol provider (OpenAI, DeepSeek, OpenRouter, Ollama, OpenAI-
// compatible). Each non-empty delta content fragment is delivered to onDelta
// in arrival order. The call returns when the stream ends; a provider or
// transport error is returned so ClassifyFailure can reduce it.
//
// Only the OpenAI wire protocol is implemented here; the QA handler reports
// other protocols as FailedPrecondition rather than pretending to stream them.
func StreamChatCompletion(ctx context.Context, cfg ProviderConfig, model, systemInstruction, userPrompt string, onDelta func(string)) error {
	spec, _ := LookupSpec(cfg.Type)
	if spec.Protocol != ProtocolOpenAI {
		return errors.Wrapf(ErrCapabilityUnsupported, "streaming chat for provider type %q", cfg.Type)
	}
	if onDelta == nil {
		onDelta = func(string) {}
	}
	// A zero client timeout leaves the deadline to the request context.
	client, err := NewOpenAIClient(cfg, NewHTTPClient(0))
	if err != nil {
		return err
	}
	params := openai.ChatCompletionNewParams{
		Model: model,
		Messages: []openai.ChatCompletionMessageParamUnion{
			openai.SystemMessage(systemInstruction),
			openai.UserMessage(userPrompt),
		},
	}
	stream := client.Chat.Completions.NewStreaming(ctx, params, RequestOptions(ctx)...)
	defer stream.Close()

	for stream.Next() {
		chunk := stream.Current()
		for _, choice := range chunk.Choices {
			// Delta.Content is the answer text; reasoning deltas use other fields.
			if delta := choice.Delta.Content; delta != "" {
				onDelta(delta)
			}
		}
	}
	if err := stream.Err(); err != nil {
		return err
	}
	return nil
}

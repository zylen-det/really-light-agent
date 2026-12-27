package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"charm.land/fantasy"
	"charm.land/fantasy/jsonrepair"
	"charm.land/fantasy/schema"
)

type streamStepCallbacks struct {
	OnChunk          func(fantasy.StreamPart) error
	OnTextDelta      func(id, text string) error
	OnReasoningStart func(id string, initial fantasy.ReasoningContent) error
	OnReasoningDelta func(id, text string) error
	OnReasoningEnd   func(id string, reasoning fantasy.ReasoningContent) error
	OnToolInputStart func(id, name string) error
	OnToolCall       func(fantasy.ToolCallContent) error
	OnToolResult     func(fantasy.ToolResultContent) error
	OnStreamFinish   func(fantasy.Usage, fantasy.FinishReason, fantasy.ProviderMetadata) error
	OnStepStart      func(stepNumber int) error
	OnRetry          fantasy.OnRetryCallback
	PrepareStep      fantasy.PrepareStepFunction
}

type stepExecResult struct {
	StepResult     fantasy.StepResult
	ShouldContinue bool
}

func runStreamSteps(
	ctx context.Context,
	lm fantasy.LanguageModel,
	tools []fantasy.AgentTool,
	cwd string,
	initialMessages []fantasy.Message,
	providerOptions fantasy.ProviderOptions,
	cb streamStepCallbacks,
) error {
	toolMap := make(map[string]fantasy.AgentTool, len(tools))
	for _, t := range tools {
		toolMap[t.Info().Name] = t
	}
	preparedTools := prepareStepTools(tools)

	var responseMessages []fantasy.Message
	var steps []fantasy.StepResult

	for stepNumber := 0; ; stepNumber++ {
		stepInputMessages := append(append([]fantasy.Message(nil), initialMessages...), responseMessages...)
		stepModel := lm

		if cb.PrepareStep != nil {
			updatedCtx, prepared, err := cb.PrepareStep(ctx, fantasy.PrepareStepFunctionOptions{
				Model:      stepModel,
				Steps:      steps,
				StepNumber: stepNumber,
				Messages:   stepInputMessages,
			})
			if err != nil {
				return err
			}
			ctx = updatedCtx
			if prepared.Messages != nil {
				stepInputMessages = prepared.Messages
			}
			if prepared.Model != nil {
				stepModel = prepared.Model
			}
		}

		if cb.OnStepStart != nil {
			_ = cb.OnStepStart(stepNumber)
		}

		toolChoice := fantasy.ToolChoiceAuto
		streamCall := fantasy.Call{
			Prompt:          stepInputMessages,
			Tools:           preparedTools,
			ToolChoice:      &toolChoice,
			ProviderOptions: providerOptions,
		}

		retryOptions := fantasy.DefaultRetryOptions()
		retryOptions.OnRetry = cb.OnRetry
		retry := fantasy.RetryWithExponentialBackoffRespectingRetryHeaders[stepExecResult](retryOptions)

		result, err := retry(ctx, func() (stepExecResult, error) {
			stream, err := stepModel.Stream(ctx, streamCall)
			if err != nil {
				return stepExecResult{}, err
			}
			return processStepStream(ctx, stream, cwd, tools, toolMap, cb)
		})
		if err != nil {
			return err
		}

		steps = append(steps, result.StepResult)
		responseMessages = append(responseMessages, toResponseMessages(result.StepResult.Content)...)

		if !result.ShouldContinue {
			break
		}
	}
	return nil
}

func prepareStepTools(tools []fantasy.AgentTool) []fantasy.Tool {
	out := make([]fantasy.Tool, 0, len(tools))
	for _, t := range tools {
		info := t.Info()
		inputSchema := map[string]any{
			"type":       "object",
			"properties": info.Parameters,
			"required":   info.Required,
		}
		schema.Normalize(inputSchema)
		out = append(out, fantasy.FunctionTool{
			Name:            info.Name,
			Description:     info.Description,
			InputSchema:     inputSchema,
			ProviderOptions: t.ProviderOptions(),
		})
	}
	return out
}

func processStepStream(
	ctx context.Context,
	stream fantasy.StreamResponse,
	cwd string,
	tools []fantasy.AgentTool,
	toolMap map[string]fantasy.AgentTool,
	cb streamStepCallbacks,
) (stepExecResult, error) {
	type activeText struct {
		content string
		options fantasy.ProviderMetadata
	}
	type activeReasoning struct {
		content string
		options fantasy.ProviderMetadata
	}
	type rawToolCall struct {
		contentIndex int
		toolCall     fantasy.ToolCallContent
	}

	var stepContent []fantasy.Content
	var stepToolCalls []fantasy.ToolCallContent
	var rawToolCalls []rawToolCall
	var stepFinishReason fantasy.FinishReason
	var stepUsage fantasy.Usage
	var stepProviderMetadata fantasy.ProviderMetadata
	var stepWarnings []fantasy.CallWarning

	activeTextContent := make(map[string]*activeText)
	activeReasoningContent := make(map[string]*activeReasoning)

	for part := range stream {
		if cb.OnChunk != nil {
			if err := cb.OnChunk(part); err != nil {
				return stepExecResult{}, err
			}
		}

		switch part.Type {
		case fantasy.StreamPartTypeWarnings:
			stepWarnings = append(stepWarnings, part.Warnings...)

		case fantasy.StreamPartTypeTextStart:
			activeTextContent[part.ID] = &activeText{
				content: part.Delta,
				options: part.ProviderMetadata,
			}
			if part.Delta != "" && cb.OnTextDelta != nil {
				if err := cb.OnTextDelta(part.ID, part.Delta); err != nil {
					return stepExecResult{}, err
				}
			}

		case fantasy.StreamPartTypeTextDelta:
			if active, exists := activeTextContent[part.ID]; exists {
				active.content += part.Delta
				if part.ProviderMetadata != nil {
					active.options = part.ProviderMetadata
				}
			} else {
				activeTextContent[part.ID] = &activeText{
					content: part.Delta,
					options: part.ProviderMetadata,
				}
			}
			if cb.OnTextDelta != nil {
				if err := cb.OnTextDelta(part.ID, part.Delta); err != nil {
					return stepExecResult{}, err
				}
			}

		case fantasy.StreamPartTypeTextEnd:
			if active, exists := activeTextContent[part.ID]; exists {
				if part.ProviderMetadata != nil {
					active.options = part.ProviderMetadata
				}
				stepContent = append(stepContent, fantasy.TextContent{
					Text:             active.content,
					ProviderMetadata: active.options,
				})
				delete(activeTextContent, part.ID)
			}

		case fantasy.StreamPartTypeReasoningStart:
			active := &activeReasoning{
				content: part.Delta,
				options: part.ProviderMetadata,
			}
			activeReasoningContent[part.ID] = active
			if cb.OnReasoningStart != nil {
				if err := cb.OnReasoningStart(part.ID, fantasy.ReasoningContent{
					Text:             active.content,
					ProviderMetadata: active.options,
				}); err != nil {
					return stepExecResult{}, err
				}
			}

		case fantasy.StreamPartTypeReasoningDelta:
			if active, exists := activeReasoningContent[part.ID]; exists {
				active.content += part.Delta
				if part.ProviderMetadata != nil {
					active.options = part.ProviderMetadata
				}
			} else {
				activeReasoningContent[part.ID] = &activeReasoning{
					content: part.Delta,
					options: part.ProviderMetadata,
				}
			}
			if cb.OnReasoningDelta != nil {
				if err := cb.OnReasoningDelta(part.ID, part.Delta); err != nil {
					return stepExecResult{}, err
				}
			}

		case fantasy.StreamPartTypeReasoningEnd:
			if active, exists := activeReasoningContent[part.ID]; exists {
				if part.ProviderMetadata != nil {
					active.options = part.ProviderMetadata
				}
				content := fantasy.ReasoningContent{
					Text:             active.content,
					ProviderMetadata: active.options,
				}
				stepContent = append(stepContent, content)
				if cb.OnReasoningEnd != nil {
					if err := cb.OnReasoningEnd(part.ID, content); err != nil {
						return stepExecResult{}, err
					}
				}
				delete(activeReasoningContent, part.ID)
			}

		case fantasy.StreamPartTypeToolInputStart:
			if cb.OnToolInputStart != nil {
				if err := cb.OnToolInputStart(part.ID, part.ToolCallName); err != nil {
					return stepExecResult{}, err
				}
			}

		case fantasy.StreamPartTypeToolCall:
			rawToolCalls = append(rawToolCalls, rawToolCall{
				contentIndex: len(stepContent),
				toolCall: fantasy.ToolCallContent{
					ToolCallID:       part.ID,
					ToolName:         part.ToolCallName,
					Input:            part.ToolCallInput,
					ProviderExecuted: part.ProviderExecuted,
					ProviderMetadata: part.ProviderMetadata,
				},
			})

		case fantasy.StreamPartTypeToolResult:
			if part.ProviderExecuted {
				resultContent := fantasy.ToolResultContent{
					ToolCallID:       part.ID,
					ToolName:         part.ToolCallName,
					ProviderExecuted: true,
					ProviderMetadata: part.ProviderMetadata,
				}
				stepContent = append(stepContent, resultContent)
				if cb.OnToolResult != nil {
					if err := cb.OnToolResult(resultContent); err != nil {
						return stepExecResult{}, err
					}
				}
			}

		case fantasy.StreamPartTypeSource:
			stepContent = append(stepContent, fantasy.SourceContent{
				SourceType:       part.SourceType,
				ID:               part.ID,
				URL:              part.URL,
				Title:            part.Title,
				ProviderMetadata: part.ProviderMetadata,
			})

		case fantasy.StreamPartTypeFinish:
			stepUsage = part.Usage
			stepFinishReason = part.FinishReason
			stepProviderMetadata = part.ProviderMetadata
			if cb.OnStreamFinish != nil {
				if err := cb.OnStreamFinish(part.Usage, part.FinishReason, part.ProviderMetadata); err != nil {
					return stepExecResult{}, err
				}
			}

		case fantasy.StreamPartTypeError:
			return stepExecResult{}, part.Error
		}
	}

	abnormalFinish := stepFinishReason == fantasy.FinishReasonLength ||
		stepFinishReason == fantasy.FinishReasonError ||
		stepFinishReason == fantasy.FinishReasonContentFilter ||
		stepFinishReason == fantasy.FinishReasonUnknown

	insertContent := func(at int, c fantasy.Content) {
		stepContent = append(stepContent, nil)
		copy(stepContent[at+1:], stepContent[at:])
		stepContent[at] = c
	}

	var pendingCalls []fantasy.ToolCallContent
	inserted := 0
	for _, raw := range rawToolCalls {
		at := raw.contentIndex + inserted
		tc := raw.toolCall
		if abnormalFinish {
			stepToolCalls = append(stepToolCalls, tc)
			insertContent(at, tc)
			inserted++
			continue
		}
		if tc.ProviderExecuted {
			insertContent(at, tc)
			inserted++
			if cb.OnToolCall != nil {
				if err := cb.OnToolCall(tc); err != nil {
					return stepExecResult{}, err
				}
			}
			continue
		}
		validated := validateAndRepairToolCall(tc, tools, toolMap)
		stepToolCalls = append(stepToolCalls, validated)
		insertContent(at, validated)
		inserted++
		if cb.OnToolCall != nil {
			if err := cb.OnToolCall(validated); err != nil {
				return stepExecResult{}, err
			}
		}
		pendingCalls = append(pendingCalls, validated)
	}

	var toolResults []fantasy.ToolResultContent
	if stepFinishReason == fantasy.FinishReasonToolCalls && len(pendingCalls) > 0 {
		toolResults = executeScheduledTools(ctx, cwd, toolMap, pendingCalls, cb.OnToolResult)
	}

	if err := ctx.Err(); err != nil {
		return stepExecResult{}, err
	}

	for _, result := range toolResults {
		stepContent = append(stepContent, result)
	}

	stepResult := fantasy.StepResult{
		Response: fantasy.Response{
			Content:          stepContent,
			FinishReason:     stepFinishReason,
			Usage:            stepUsage,
			Warnings:         stepWarnings,
			ProviderMetadata: stepProviderMetadata,
		},
		Messages: toResponseMessages(stepContent),
	}

	shouldContinue := len(stepToolCalls) > 0 && stepFinishReason == fantasy.FinishReasonToolCalls && !hasStopTurn(toolResults)
	return stepExecResult{
		StepResult:     stepResult,
		ShouldContinue: shouldContinue,
	}, nil
}

func validateAndRepairToolCall(tc fantasy.ToolCallContent, tools []fantasy.AgentTool, toolMap map[string]fantasy.AgentTool) fantasy.ToolCallContent {
	if err := validateToolCall(tc, tools, toolMap); err == nil {
		return tc
	} else {
		if repaired, repairErr := jsonrepair.RepairJSON(tc.Input); repairErr == nil && repaired != tc.Input {
			repairedCall := tc
			repairedCall.Input = repaired
			if validateToolCall(repairedCall, tools, toolMap) == nil {
				return repairedCall
			}
		}
		tc.Invalid = true
		tc.ValidationError = err
		return tc
	}
}

func validateToolCall(tc fantasy.ToolCallContent, tools []fantasy.AgentTool, toolMap map[string]fantasy.AgentTool) error {
	tool, ok := toolMap[tc.ToolName]
	if !ok || tool == nil {
		names := make([]string, 0, len(tools))
		for _, t := range tools {
			names = append(names, t.Info().Name)
		}
		return fmt.Errorf("tool not found: %s. Available tools: %s", tc.ToolName, strings.Join(names, ", "))
	}
	var input map[string]any
	if err := json.Unmarshal([]byte(tc.Input), &input); err != nil {
		return fmt.Errorf("invalid JSON input: %w", err)
	}
	info := tool.Info()
	for _, reqField := range info.Required {
		if _, exists := input[reqField]; !exists {
			return fmt.Errorf("missing required parameter: %s", reqField)
		}
	}
	return nil
}

func hasStopTurn(results []fantasy.ToolResultContent) bool {
	return slices.ContainsFunc(results, func(r fantasy.ToolResultContent) bool {
		return r.StopTurn
	})
}

func toResponseMessages(content []fantasy.Content) []fantasy.Message {
	var assistantParts []fantasy.MessagePart
	var toolParts []fantasy.MessagePart

	for _, c := range content {
		switch c.GetType() {
		case fantasy.ContentTypeText:
			text, ok := fantasy.AsContentType[fantasy.TextContent](c)
			if !ok {
				continue
			}
			assistantParts = append(assistantParts, fantasy.TextPart{
				Text:            text.Text,
				ProviderOptions: fantasy.ProviderOptions(text.ProviderMetadata),
			})
		case fantasy.ContentTypeReasoning:
			reasoning, ok := fantasy.AsContentType[fantasy.ReasoningContent](c)
			if !ok {
				continue
			}
			assistantParts = append(assistantParts, fantasy.ReasoningPart{
				Text:            reasoning.Text,
				ProviderOptions: fantasy.ProviderOptions(reasoning.ProviderMetadata),
			})
		case fantasy.ContentTypeToolCall:
			toolCall, ok := fantasy.AsContentType[fantasy.ToolCallContent](c)
			if !ok {
				continue
			}
			assistantParts = append(assistantParts, fantasy.ToolCallPart{
				ToolCallID:       toolCall.ToolCallID,
				ToolName:         toolCall.ToolName,
				Input:            toolCall.Input,
				ProviderExecuted: toolCall.ProviderExecuted,
				ProviderOptions:  fantasy.ProviderOptions(toolCall.ProviderMetadata),
			})
		case fantasy.ContentTypeFile:
			file, ok := fantasy.AsContentType[fantasy.FileContent](c)
			if !ok {
				continue
			}
			assistantParts = append(assistantParts, fantasy.FilePart{
				Data:            file.Data,
				MediaType:       file.MediaType,
				ProviderOptions: fantasy.ProviderOptions(file.ProviderMetadata),
			})
		case fantasy.ContentTypeSource:
			continue
		case fantasy.ContentTypeToolResult:
			result, ok := fantasy.AsContentType[fantasy.ToolResultContent](c)
			if !ok {
				continue
			}
			resultPart := fantasy.ToolResultPart{
				ToolCallID:       result.ToolCallID,
				Output:           result.Result,
				ProviderExecuted: result.ProviderExecuted,
				ProviderOptions:  fantasy.ProviderOptions(result.ProviderMetadata),
				ClientMetadata:   result.ClientMetadata,
			}
			if result.ProviderExecuted {
				assistantParts = append(assistantParts, resultPart)
			} else {
				toolParts = append(toolParts, resultPart)
			}
		}
	}

	var messages []fantasy.Message
	if len(assistantParts) > 0 {
		messages = append(messages, fantasy.Message{
			Role:    fantasy.MessageRoleAssistant,
			Content: assistantParts,
		})
	}
	if len(toolParts) > 0 {
		messages = append(messages, fantasy.Message{
			Role:    fantasy.MessageRoleTool,
			Content: toolParts,
		})
	}
	return messages
}

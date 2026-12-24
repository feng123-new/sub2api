package openai_ws_v2

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/Wei-Shaw/sub2api/internal/pkg/openai"
)

func TestPassthroughAstraObservationByResponseID(t *testing.T) {
	t.Parallel()

	state := &relayState{}
	start := time.Now()
	var turns []RelayTurnResult
	onTurn := func(turn RelayTurnResult) { turns = append(turns, turn) }
	observe := func(frame string) {
		event := observeUpstreamMessage(state, []byte(frame), start, time.Now, nil)
		emitTurnComplete(onTurn, state, event)
	}
	observe(`{"type":"response.created","top_p":0.75,"safety_buffering":false,"response":{"id":"a","model":"gpt-6.3-astra"}}`)
	observe(`{"type":"response.created","top_p":null,"safety_buffering":null,"response":{"id":"b","model":"gpt-6.3-astra"}}`)
	observe(`{"type":"response.completed","response":{"id":"a","status":"completed","usage":{"input_tokens":2,"output_tokens":3,"output_tokens_details":{"reasoning_tokens":0}}}}`)
	observe(`{"type":"response.completed","response":{"id":"b","status":"completed","usage":{"input_tokens":1,"output_tokens":1,"output_tokens_details":{"reasoning_tokens":null}}}}`)

	require.Len(t, turns, 2)
	require.Equal(t, "a", turns[0].RequestID)
	topP, buffering, reasoning := 0.75, false, int64(0)
	require.Equal(t, openai.AstraObservation{
		TopP: &topP, SafetyBuffering: &buffering, ReasoningTokens: &reasoning, Completed: true,
	}, turns[0].Astra)
	require.Equal(t, "b", turns[1].RequestID)
	require.Equal(t, openai.AstraObservation{Completed: true}, turns[1].Astra)
	var result RelayResult
	enrichResult(&result, state, 0)
	require.Equal(t, "b", result.RequestID)
	require.Equal(t, turns[1].Astra, result.Astra)

	observe(`{"type":"response.created","top_p":1,"response":{"id":"retry"}}`)
	enrichResult(&result, state, 0)
	require.Equal(t, openai.AstraObservation{}, result.Astra)
	observe(`{"type":"response.failed","response":{"id":"retry","status":"failed"}}`)
	require.Len(t, turns, 3)
	require.Equal(t, openai.AstraObservation{}, turns[2].Astra)
	enrichResult(&result, state, 0)
	require.Equal(t, "retry", result.RequestID)
	require.Equal(t, openai.AstraObservation{}, result.Astra)
}

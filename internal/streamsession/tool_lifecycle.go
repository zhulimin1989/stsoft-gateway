package streamsession

import (
	"encoding/json"
	"sort"

	"github.com/tokenplatform/gateway/internal/model"
)

type toolCallAccumulator struct {
	calls map[int]*toolCallState
	order []int
}

type toolCallState struct {
	index     int
	id        string
	typeName  string
	name      string
	arguments string
}

func (a *toolCallAccumulator) add(delta model.ToolCallDelta) {
	if a.calls == nil {
		a.calls = make(map[int]*toolCallState)
	}
	idx := delta.Index
	state := a.calls[idx]
	if state == nil {
		state = &toolCallState{index: idx}
		a.calls[idx] = state
		a.order = append(a.order, idx)
	}
	if delta.ID != "" {
		state.id = delta.ID
	}
	if delta.Type != "" {
		state.typeName = delta.Type
	}
	if delta.Function.Name != "" {
		state.name = delta.Function.Name
	}
	if delta.Function.Arguments != "" {
		state.arguments += delta.Function.Arguments
	}
}

func (a *toolCallAccumulator) finalize() ([]model.ToolCall, []model.InvalidToolCall) {
	if a == nil || len(a.calls) == 0 {
		return nil, nil
	}
	order := append([]int(nil), a.order...)
	if len(order) == 0 {
		for idx := range a.calls {
			order = append(order, idx)
		}
		sort.Ints(order)
	}
	var completed []model.ToolCall
	var invalid []model.InvalidToolCall
	for _, idx := range order {
		state := a.calls[idx]
		if state == nil {
			continue
		}
		if state.id == "" || state.name == "" {
			invalid = append(invalid, model.InvalidToolCall{
				Index:     idx,
				ID:        state.id,
				Name:      state.name,
				Arguments: state.arguments,
				Reason:    "missing_tool_metadata",
			})
			continue
		}
		if state.arguments != "" && !json.Valid([]byte(state.arguments)) {
			invalid = append(invalid, model.InvalidToolCall{
				Index:     idx,
				ID:        state.id,
				Name:      state.name,
				Arguments: state.arguments,
				Reason:    "invalid_json_arguments",
			})
			continue
		}
		typeName := state.typeName
		if typeName == "" {
			typeName = "function"
		}
		completed = append(completed, model.ToolCall{
			ID:   state.id,
			Type: typeName,
			Function: model.FunctionCall{
				Name:      state.name,
				Arguments: state.arguments,
			},
		})
	}
	a.calls = nil
	a.order = nil
	return completed, invalid
}

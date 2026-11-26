package model

import "strings"

const (
	CapabilityChat            = "chat"
	CapabilityStream          = "stream"
	CapabilityTools           = "tools"
	CapabilityStreamingTools  = "streaming_tools"
	CapabilityJSONMode        = "json_mode"
	CapabilityVision          = "vision"
	CapabilityReasoning       = "reasoning"
	CapabilityEmbeddings      = "embeddings"
	CapabilityRerank          = "rerank"
	CapabilityImageGeneration = "image_generation"
	CapabilityVideoGeneration = "video_generation"
	CapabilityFunctionCalling = "function_calling"
)

func NormalizeCapability(name string) string {
	name = strings.ToLower(strings.TrimSpace(name))
	switch name {
	case CapabilityFunctionCalling:
		return CapabilityTools
	default:
		return name
	}
}

func NormalizeCapabilities(names []string) []string {
	if len(names) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(names))
	var out []string
	for _, name := range names {
		normalized := NormalizeCapability(name)
		if normalized == "" {
			continue
		}
		if _, ok := seen[normalized]; ok {
			continue
		}
		seen[normalized] = struct{}{}
		out = append(out, normalized)
	}
	return out
}

func NormalizeLowerStrings(values []string) []string {
	if len(values) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(values))
	var out []string
	for _, value := range values {
		value = strings.ToLower(strings.TrimSpace(value))
		if value == "" {
			continue
		}
		if _, ok := seen[value]; ok {
			continue
		}
		seen[value] = struct{}{}
		out = append(out, value)
	}
	return out
}

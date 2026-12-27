package tasks

import "fuckgpt-go/internal/core"

func coreToInt(v any, def int) int { return core.ToInt(v, def) }
func coreStr(v any) string         { return core.Str(v) }
func coreTruthy(v any) bool        { return core.Truthy(v) }

func listOf(v any) []any { return core.AsAnyList(v) }

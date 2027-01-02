package telemetry

import (
	"fmt"
	"math"
)

// QuantileArgsError describes the domain-independent [level, field] argument
// contract of a quantile function while preserving the caller-provided JSON path.
type QuantileArgsError struct {
	Function     string
	FunctionPath string
	Path         string
}

func (e *QuantileArgsError) Error() string {
	return fmt.Sprintf("%s at %s.%s must be exactly [level, field], with a numeric level in [0,1] first and a string field second", e.Function, e.FunctionPath, e.Function)
}

// ValidateQuantileFunction validates $quantile when present in an aggregation
// function. Other aggregation functions are left unchanged.
func ValidateQuantileFunction(function map[string]interface{}, functionPath string) *QuantileArgsError {
	return ValidateQuantileArgs(function, "$quantile", functionPath)
}

// ValidateQuantileArgs validates the named [level, field] function, such as
// $quantile or $quantile_exact, when present in an aggregation function.
func ValidateQuantileArgs(function map[string]interface{}, name, functionPath string) *QuantileArgsError {
	rawArgs, ok := function[name]
	if !ok {
		return nil
	}
	fail := func(suffix string) *QuantileArgsError {
		return &QuantileArgsError{Function: name, FunctionPath: functionPath, Path: functionPath + "." + name + suffix}
	}

	args, ok := rawArgs.([]interface{})
	if !ok || len(args) != 2 {
		return fail("")
	}
	level, ok := args[0].(float64)
	if !ok || math.IsNaN(level) || level < 0 || level > 1 {
		return fail("[0]")
	}
	if _, ok := args[1].(string); !ok {
		return fail("[1]")
	}

	return nil
}

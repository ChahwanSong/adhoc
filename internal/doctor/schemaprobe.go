package doctor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os/exec"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

// The structured-output probe (`adhoc doctor --probe`, check probe.schema)
// sends the same kind of call as the flow planner and reviewer
// (flow.plannerArgs): `claude -p --output-format json --json-schema …`.
// Claude Code turns the schema into a synthetic StructuredOutput tool and
// puts its input in the result's structured_output field
// (docs/research/spikes/headless.md); a gateway that drops tool schemas
// breaks flows even though plain requests work. The same result also tells
// which model the gateway served (modelUsage) and whether it reports a cost
// (total_cost_usd), which the flow budgets rely on.

// SchemaProbeSchema is the probe's --json-schema: one required boolean.
const SchemaProbeSchema = `{"type":"object","properties":{"ok":{"type":"boolean"}},"required":["ok"],"additionalProperties":false}`

// SchemaProbePrompt is the probe's one-turn prompt.
const SchemaProbePrompt = "Return ok set to true."

// SchemaProbeTimeout bounds the structured-output probe (inside the probe
// checks' DefaultProbeTimeout).
const SchemaProbeTimeout = 60 * time.Second

// SchemaProbeDefaultModel is the probe's model when [flow] model is empty:
// the cheapest alias.
const SchemaProbeDefaultModel = "haiku"

// modelAliases are the aliases claude resolves itself (through
// ANTHROPIC_DEFAULT_<ALIAS>_MODEL behind a gateway): only for these can the
// probe tell that the served model is not the requested one.
var modelAliases = []string{"haiku", "sonnet", "opus"}

// modelVarNames are the variables that map claude's model names; a served
// model equal to one of their values is shown by the variable's name, since
// doctor never prints an ANTHROPIC_* value. Alias-specific names come first.
var modelVarNames = []string{"ANTHROPIC_DEFAULT_HAIKU_MODEL", "ANTHROPIC_DEFAULT_SONNET_MODEL",
	"ANTHROPIC_DEFAULT_OPUS_MODEL", "ANTHROPIC_SMALL_FAST_MODEL", "ANTHROPIC_MODEL"}

// maxShownModels caps the served models listed in a detail.
const maxShownModels = 4

// SchemaProbeArgs returns the probe's claude arguments (without the binary).
// Like the planner's call it is one --output-format json turn with a
// --json-schema; like ProbeArgs it leaves no transcript, loads no MCP server
// and reads only the user's settings. An empty model means
// SchemaProbeDefaultModel.
func SchemaProbeArgs(model string) []string {
	if model == "" {
		model = SchemaProbeDefaultModel
	}
	return []string{"-p", "--output-format", "json", "--json-schema", SchemaProbeSchema,
		"--no-session-persistence", "--strict-mcp-config", "--setting-sources", "user",
		"--model", model, "--", SchemaProbePrompt}
}

// SchemaProbeResult is the outcome of the structured-output probe.
type SchemaProbeResult struct {
	// OK: the request succeeded (no error class). Structured: its result
	// carried a structured_output that matches SchemaProbeSchema.
	OK         bool   `json:"ok"`
	Structured bool   `json:"structured"`
	Requested  string `json:"requested"`
	// Models are the served models (the keys of result.modelUsage), sorted
	// and sanitized; one equal to the value of a model variable reads
	// "$NAME" instead.
	Models       []string `json:"models,omitempty"`
	CostUSD      float64  `json:"costUSD,omitempty"`
	CostReported bool     `json:"costReported"` // total_cost_usd present and > 0
	ErrorClass   string   `json:"errorClass,omitempty"`
	// Subtype is the result's subtype when it failed for lack of structured
	// output (error_max_structured_output_retries).
	Subtype string `json:"subtype,omitempty"`
	Detail  string `json:"detail,omitempty"`
}

// schemaProbeWith runs the probe through run within timeout (0 = ctx's
// deadline only) and classifies it. Every value in secrets, and anything
// shaped like a credential, is masked in Detail and Models; modelVars maps
// a model variable's value to its name.
func schemaProbeWith(ctx context.Context, run func(context.Context, string, ...string) ([]byte, error),
	claudeBin, model string, secrets []string, modelVars map[string]string, timeout time.Duration) SchemaProbeResult {
	if model == "" {
		model = SchemaProbeDefaultModel
	}
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	res := schemaProbeRaw(ctx, run, claudeBin, model)
	res.Detail = Redact(res.Detail, secrets)
	for i, m := range res.Models {
		if name, ok := modelVars[m]; ok && m != model {
			res.Models[i] = "$" + name
			continue
		}
		res.Models[i] = Redact(m, secrets)
	}
	return res
}

func schemaProbeRaw(ctx context.Context, run func(context.Context, string, ...string) ([]byte, error), claudeBin, model string) SchemaProbeResult {
	res := SchemaProbeResult{Requested: model}
	limit := "the time limit"
	if dl, has := ctx.Deadline(); has {
		limit = time.Until(dl).Round(time.Second).String()
	}
	out, err := execCtx(ctx, run, claudeBin, SchemaProbeArgs(model)...)
	switch {
	case errors.Is(err, exec.ErrNotFound) || errors.Is(err, fs.ErrNotExist):
		res.ErrorClass, res.Detail = ProbeUnknown, claudeBin+" not found"
		return res
	case errors.Is(err, errTimeout):
		res.ErrorClass, res.Detail = ProbeNetwork, "no answer within "+limit
		return res
	}
	var stderr []byte
	var ee *ExitError
	if errors.As(err, &ee) {
		stderr = ee.Stderr
	}
	base := parseProbe(out, stderr, err)
	last := lastResult(out)
	if last != nil {
		res.Models = servedModels(last.ModelUsage)
		if last.TotalCostUSD != nil && *last.TotalCostUSD > 0 {
			res.CostUSD, res.CostReported = *last.TotalCostUSD, true
		}
	}
	if !base.OK {
		// The request went through but claude gave up on the schema
		// (error_max_structured_output_retries): a structured-output
		// failure, not a transport one.
		if last != nil && strings.Contains(last.Subtype, "structured_output") && base.APIStatus == 0 {
			res.OK, res.Subtype = true, cleanText(last.Subtype)
			return res
		}
		res.ErrorClass, res.Detail = base.ErrorClass, base.Detail
		return res
	}
	res.OK = true
	res.Structured = validStructured(last.StructuredOutput)
	return res
}

// lastResult is the last result event of claude's output (the one
// parseProbe judges), nil when there is none.
func lastResult(stdout []byte) *streamEvent {
	events := decodeEvents(stdout)
	for i := len(events) - 1; i >= 0; i-- {
		if events[i].Type == "result" {
			return &events[i]
		}
	}
	return nil
}

// validStructured reports whether raw is an object with a boolean "ok"
// (SchemaProbeSchema; the value itself does not matter: any boolean proves
// the schema reached the model).
func validStructured(raw json.RawMessage) bool {
	var obj map[string]json.RawMessage
	if json.Unmarshal(raw, &obj) != nil || obj == nil {
		return false
	}
	var ok bool
	return obj["ok"] != nil && json.Unmarshal(obj["ok"], &ok) == nil
}

// servedModels returns the sorted, sanitized keys of modelUsage.
func servedModels(usage map[string]json.RawMessage) []string {
	var out []string
	for m := range usage {
		if m = cleanText(m); m != "" {
			out = append(out, m)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// cleanText makes external text safe for one line of doctor output: no
// control characters, at most 80 bytes.
func cleanText(s string) string {
	const max = 80
	s = strings.Join(strings.Fields(stripControl(s)), " ")
	if len(s) <= max {
		return s
	}
	cut := max
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "…"
}

// modelVars maps the values of the model variables (environment, then the
// env block of ~/.claude/settings.json, which claude applies over it) to
// their names.
func modelVars(environ []string, settingsEnv map[string]string) map[string]string {
	vals := map[string]string{}
	for _, kv := range environ {
		k, v, _ := strings.Cut(kv, "=")
		if slices.Contains(modelVarNames, k) && v != "" {
			vals[k] = v
		}
	}
	for _, k := range modelVarNames {
		if v := settingsEnv[k]; v != "" {
			vals[k] = v
		}
	}
	out := map[string]string{}
	for _, k := range modelVarNames {
		if v, ok := vals[k]; ok {
			if _, taken := out[v]; !taken {
				out[v] = k
			}
		}
	}
	return out
}

// checkSchemaProbe is check probe.schema.
func checkSchemaProbe(ctx context.Context, r *runner) Check {
	if !r.probe {
		return skip("not run ('adhoc doctor --probe' also checks structured output)")
	}
	bin := r.env.Paths.ClaudeBinary(r.env.Config.Claude.Binary)
	model := r.env.Config.Flow.Model
	environ := r.env.Environ()
	settingsEnv := r.settingsEnv()
	res := schemaProbeWith(ctx, r.env.ProbeExec, bin, model, SecretValues(environ, settingsEnv),
		modelVars(environ, settingsEnv), SchemaProbeTimeout)
	return schemaProbeCheck(res, model != "", usesGateway(environ, settingsEnv))
}

// Hints of check probe.schema.
const (
	schemaHintPassthrough = "the flow planner and reviewer call claude -p --json-schema; the gateway must pass the tool schema through (structured output), or flows cannot plan or review"
	schemaHintNoCost      = "gateway reports no cost: USD budgets use estimates; prefer token budgets"
)

// schemaProbeCheck turns a probe result into the check. fromFlow: the model
// came from [flow] model (else it is SchemaProbeDefaultModel); gateway:
// claude talks to a gateway (usesGateway).
func schemaProbeCheck(res SchemaProbeResult, fromFlow, gateway bool) Check {
	if !res.OK {
		detail := strings.TrimSpace(strings.ReplaceAll(res.Detail, claudeModelAdvice, ""))
		hint := probeHints[res.ErrorClass]
		switch res.ErrorClass {
		case ProbeModel:
			hint = schemaModelHint(res.Requested, fromFlow, gateway)
		case ProbeUnknown:
			hint = fmt.Sprintf("run it by hand:\n  claude -p --output-format json --json-schema '%s' --model %s -- %q < /dev/null",
				SchemaProbeSchema, res.Requested, SchemaProbePrompt)
		}
		return fail(res.ErrorClass+": "+orDefault(detail, "no details"), hint)
	}
	if !res.Structured {
		detail := fmt.Sprintf("no structured_output in the result (requested %s)", res.Requested)
		if res.Subtype != "" {
			detail += "; claude: " + res.Subtype
		}
		return fail(detail, schemaHintPassthrough)
	}
	detail := fmt.Sprintf("structured output OK; requested %s, served %s", res.Requested, shownModels(res.Models))
	var hints []string
	if !res.CostReported {
		hints = append(hints, schemaHintNoCost)
	}
	if remapped(res.Requested, res.Models) {
		hints = append(hints, fmt.Sprintf("the gateway serves %s for %s; set [flow] model to a model id it serves if that is not intended",
			shownModels(res.Models), res.Requested))
	}
	if len(hints) > 0 {
		return warn(detail, strings.Join(hints, "\n"))
	}
	return pass(detail + "; cost reported")
}

// remapped reports whether the requested model is a claude alias that none
// of the served models carries (case-insensitive). A model shown as the
// alias's own variable ($ANTHROPIC_DEFAULT_<ALIAS>_MODEL) is a mapping the
// user configured, not a surprise. No served model listed: unknown, false.
func remapped(requested string, models []string) bool {
	alias := strings.ToLower(requested)
	if !slices.Contains(modelAliases, alias) || len(models) == 0 {
		return false
	}
	own := "$ANTHROPIC_DEFAULT_" + strings.ToUpper(alias) + "_MODEL"
	for _, m := range models {
		if m == own || strings.Contains(strings.ToLower(m), alias) {
			return false
		}
	}
	return true
}

// shownModels lists at most maxShownModels models ("unknown" for none).
func shownModels(models []string) string {
	switch {
	case len(models) == 0:
		return "unknown"
	case len(models) > maxShownModels:
		return fmt.Sprintf("%s (+%d more)", strings.Join(models[:maxShownModels], ", "), len(models)-maxShownModels)
	}
	return strings.Join(models, ", ")
}

// schemaModelHint is the hint for a probe model the API does not know.
func schemaModelHint(model string, fromFlow, gateway bool) string {
	var hint string
	if fromFlow {
		hint = fmt.Sprintf("[flow] model %q is unknown to the API: fix [flow] model in the adhoc config.toml", model)
	} else {
		hint = fmt.Sprintf("the probe asks for %q because [flow] model is empty: set [flow] model in the adhoc config.toml to a model the API serves", model)
	}
	if gateway {
		hint += ", or set ANTHROPIC_DEFAULT_{HAIKU,SONNET,OPUS}_MODEL to names your gateway serves"
	}
	return hint
}

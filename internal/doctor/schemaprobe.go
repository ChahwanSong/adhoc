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

// requestedDefault is how the probe names the model it asks for when
// [flow] model is empty: it sends no --model, like the flow, so claude
// picks (ANTHROPIC_MODEL, the settings' model, its own default).
const requestedDefault = "claude's default"

// modelAliases are the aliases claude resolves itself (through
// ANTHROPIC_DEFAULT_<ALIAS>_MODEL behind a gateway): only for these can the
// probe tell that the served model is not the requested one.
var modelAliases = []string{"haiku", "sonnet", "opus"}

// maxShownModels caps the served models listed in a detail.
const maxShownModels = 4

// SchemaProbeArgs returns the probe's claude arguments (without the binary).
// Like the planner's call it is one --output-format json turn with a
// --json-schema; like ProbeArgs it leaves no transcript, loads no MCP server
// and reads only the user's settings. An empty model sends no --model, as
// the flow does when [flow] model is empty (claude's own default, which a
// gateway may map to a model such as glm-5.3).
func SchemaProbeArgs(model string) []string {
	args := []string{"-p", "--output-format", "json", "--json-schema", SchemaProbeSchema,
		"--no-session-persistence", "--strict-mcp-config", "--setting-sources", "user"}
	if model != "" {
		args = append(args, "--model", model)
	}
	return append(args, "--", SchemaProbePrompt)
}

// SchemaProbeResult is the outcome of the structured-output probe.
type SchemaProbeResult struct {
	// OK: the request succeeded (no error class). Structured: its result
	// carried a structured_output that matches SchemaProbeSchema.
	OK         bool `json:"ok"`
	Structured bool `json:"structured"`
	// Requested is the --model sent ("" = none: claude's default).
	Requested string `json:"requested"`
	// Models are the served models (the keys of result.modelUsage), sorted
	// and sanitized. ModelVars names, for a served model equal to the value
	// of a model variable (ANTHROPIC_MODEL, ANTHROPIC_DEFAULT_*_MODEL …),
	// those variables, most specific first; a served model equal to the
	// requested one gets no entry (--model set it).
	Models       []string            `json:"models,omitempty"`
	ModelVars    map[string][]string `json:"modelVars,omitempty"`
	CostUSD      float64             `json:"costUSD,omitempty"`
	CostReported bool                `json:"costReported"` // total_cost_usd present and > 0
	ErrorClass   string              `json:"errorClass,omitempty"`
	// Subtype is the result's subtype when it failed for lack of structured
	// output (error_max_structured_output_retries).
	Subtype string `json:"subtype,omitempty"`
	Detail  string `json:"detail,omitempty"`
}

// schemaProbeWith runs the probe through run within timeout (0 = ctx's
// deadline only) and classifies it. Every value in secrets, and anything
// shaped like a credential, is masked in Detail and Models; modelVars maps
// a model variable's value to its names. An empty model sends no --model.
func schemaProbeWith(ctx context.Context, run func(context.Context, string, ...string) ([]byte, error),
	claudeBin, model string, secrets []string, modelVars map[string][]string, timeout time.Duration) SchemaProbeResult {
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	res := schemaProbeRaw(ctx, run, claudeBin, model)
	res.Detail = Redact(res.Detail, secrets)
	for i, m := range res.Models {
		if names, ok := modelVars[m]; ok {
			if m == model {
				// --model set it, not the variable that happens to
				// hold the same id.
				continue
			}
			if res.ModelVars == nil {
				res.ModelVars = map[string][]string{}
			}
			res.ModelVars[m] = names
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

// modelVars maps the values of the model id variables (modelIDVar; from
// the environment, then the env block of ~/.claude/settings.json, which
// claude applies over it) to their names, most specific first
// (modelVarRank).
func modelVars(environ []string, settingsEnv map[string]string) map[string][]string {
	vals := map[string]string{}
	for _, kv := range environ {
		k, v, _ := strings.Cut(kv, "=")
		if modelIDVar(k) && v != "" {
			vals[k] = v
		}
	}
	for k, v := range settingsEnv {
		if modelIDVar(k) && v != "" {
			vals[k] = v
		}
	}
	names := make([]string, 0, len(vals))
	for k := range vals {
		names = append(names, k)
	}
	slices.SortFunc(names, func(a, b string) int {
		if ra, rb := modelVarRank(a), modelVarRank(b); ra != rb {
			return ra - rb
		}
		return strings.Compare(a, b)
	})
	out := map[string][]string{}
	for _, k := range names {
		v := cleanText(vals[k])
		out[v] = append(out[v], k)
	}
	return out
}

// modelVarRank orders model variables from the most specific mapping
// (ANTHROPIC_DEFAULT_<ALIAS>_MODEL) to the catch-all ANTHROPIC_MODEL.
func modelVarRank(k string) int {
	switch k {
	case "ANTHROPIC_SMALL_FAST_MODEL":
		return 1
	case "ANTHROPIC_CUSTOM_MODEL_OPTION":
		return 2
	case "ANTHROPIC_DEFAULT_MODEL":
		return 3
	case "ANTHROPIC_MODEL":
		return 4
	}
	return 0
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
	schemaHintNoCost      = "gateway reports no cost: a flow's USD budget is not enforced (flow show says 'USD budget not enforced'); use --budget-tokens / [flow] budget_tokens"
)

// schemaProbeCheck turns a probe result into the check. fromFlow: the model
// came from [flow] model (else the probe sent no --model); gateway: claude
// talks to a gateway (usesGateway).
func schemaProbeCheck(res SchemaProbeResult, fromFlow, gateway bool) Check {
	requested := orDefault(res.Requested, requestedDefault)
	if !res.OK {
		detail := strings.TrimSpace(strings.ReplaceAll(res.Detail, claudeModelAdvice, ""))
		hint := probeHints[res.ErrorClass]
		switch res.ErrorClass {
		case ProbeModel:
			hint = schemaModelHint(res.Requested, fromFlow, gateway)
		case ProbeUnknown:
			model := ""
			if res.Requested != "" {
				model = " --model " + res.Requested
			}
			hint = fmt.Sprintf("run it by hand:\n  claude -p --output-format json --json-schema '%s'%s -- %q < /dev/null",
				SchemaProbeSchema, model, SchemaProbePrompt)
		}
		return fail(res.ErrorClass+": "+orDefault(detail, "no details"), hint)
	}
	if !res.Structured {
		detail := fmt.Sprintf("no structured_output in the result (requested %s)", requested)
		if res.Subtype != "" {
			detail += "; claude: " + res.Subtype
		}
		return fail(detail, schemaHintPassthrough)
	}
	served := shownModels(res.Models, res.ModelVars)
	detail := fmt.Sprintf("structured output OK; requested %s, served %s", requested, served)
	var hints []string
	if !res.CostReported {
		hints = append(hints, schemaHintNoCost)
	}
	if remapped(res.Requested, res.Models, res.ModelVars) {
		hints = append(hints, fmt.Sprintf("the gateway serves %s for %s; set [flow] model to a model id it serves if that is not intended",
			served, res.Requested))
	}
	if len(hints) > 0 {
		return warn(detail, strings.Join(hints, "\n"))
	}
	return pass(detail + "; cost reported")
}

// remapped reports whether the requested model is a claude alias that none
// of the served models carries (case-insensitive). A model that is the
// value of the alias's own variable (ANTHROPIC_DEFAULT_<ALIAS>_MODEL) is a
// mapping the user configured, not a surprise. No --model (claude's
// default) or no served model listed: nothing to compare, false.
func remapped(requested string, models []string, vars map[string][]string) bool {
	alias := strings.ToLower(requested)
	if !slices.Contains(modelAliases, alias) || len(models) == 0 {
		return false
	}
	own := "ANTHROPIC_DEFAULT_" + strings.ToUpper(alias) + "_MODEL"
	for _, m := range models {
		if slices.Contains(vars[m], own) || strings.Contains(strings.ToLower(m), alias) {
			return false
		}
	}
	return true
}

// shownModels lists at most maxShownModels models ("unknown" for none),
// each followed by the most specific variable it is the value of, e.g.
// "glm-5.3 ($ANTHROPIC_MODEL)".
func shownModels(models []string, vars map[string][]string) string {
	if len(models) == 0 {
		return "unknown"
	}
	shown := make([]string, 0, min(len(models), maxShownModels))
	for _, m := range models[:min(len(models), maxShownModels)] {
		if names := vars[m]; len(names) > 0 {
			m += " ($" + names[0] + ")"
		}
		shown = append(shown, m)
	}
	s := strings.Join(shown, ", ")
	if len(models) > maxShownModels {
		s += fmt.Sprintf(" (+%d more)", len(models)-maxShownModels)
	}
	return s
}

// schemaModelHint is the hint for a probe model the API does not know.
func schemaModelHint(model string, fromFlow, gateway bool) string {
	if fromFlow {
		hint := fmt.Sprintf("[flow] model %q is unknown to the API: set [flow] model in the adhoc config.toml to a model id it serves (e.g. \"glm-5.3\")", model)
		if gateway {
			hint += aliasModelAdvice(model)
		}
		return hint
	}
	hint := "claude's default model was rejected (with [flow] model empty, flows send no --model either): " +
		"set [flow] model in the adhoc config.toml to a model id the API serves (e.g. \"glm-5.3\")"
	if gateway {
		hint += gatewayModelAdvice
	}
	return hint
}

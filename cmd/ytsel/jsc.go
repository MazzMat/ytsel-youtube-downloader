package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"

	"github.com/dop251/goja"
)

// Solver delle challenge JS di YouTube: è il progetto yt-dlp/ejs (licenza Unlicense),
// lo stesso usato da yt-dlp, eseguito col motore JavaScript goja (Go puro).

//go:embed solver/lib.min.js
var solverLib string

//go:embed solver/core.min.js
var solverCore string

const solverGlue = `
function require(name) {
  const result = (lib?.lib ?? lib)[name];
  if (!result) { throw "Missing library: " + name; }
  return result;
}
if (typeof structuredClone !== "function") {
  var structuredClone = function (x) { return JSON.parse(JSON.stringify(x)); };
}
`

type jscResponse struct {
	Type      string `json:"type"`
	Error     string `json:"error"`
	Responses []struct {
		Type  string            `json:"type"`
		Error string            `json:"error"`
		Data  map[string]string `json:"data"`
	} `json:"responses"`
}

func solveJS(ctx context.Context, player string, nChallenges, sigChallenges []string) (nRes, sigRes map[string]string, err error) {
	type req struct {
		Type       string   `json:"type"`
		Challenges []string `json:"challenges"`
	}
	var reqs []req
	if len(nChallenges) > 0 {
		reqs = append(reqs, req{"n", nChallenges})
	}
	if len(sigChallenges) > 0 {
		reqs = append(reqs, req{"sig", sigChallenges})
	}
	input, _ := json.Marshal(map[string]any{
		"type":                "player",
		"player":              player,
		"requests":            reqs,
		"output_preprocessed": false,
	})
	script := solverLib + solverGlue + solverCore + "\nJSON.stringify(jsc.default(" + string(input) + "));"

	vm := goja.New()
	noop := func(goja.FunctionCall) goja.Value { return goja.Undefined() }
	console := vm.NewObject()
	for _, k := range []string{"log", "warn", "error", "info", "debug"} {
		_ = console.Set(k, noop)
	}
	_ = vm.Set("console", console)

	// interrompe il motore JS se l'operazione viene annullata
	stop := context.AfterFunc(ctx, func() { vm.Interrupt("annullato") })
	defer stop()

	val, err := vm.RunString(script)
	if ctx.Err() != nil {
		return nil, nil, ctx.Err()
	}
	if err != nil {
		return nil, nil, fmt.Errorf("solver JS: %w", err)
	}
	var out jscResponse
	if err := json.Unmarshal([]byte(val.String()), &out); err != nil {
		return nil, nil, fmt.Errorf("solver JS: risposta non valida: %w", err)
	}
	if out.Type == "error" {
		return nil, nil, fmt.Errorf("solver JS: %s", out.Error)
	}
	if len(out.Responses) != len(reqs) {
		return nil, nil, fmt.Errorf("solver JS: risposte inattese")
	}
	nRes, sigRes = map[string]string{}, map[string]string{}
	for i, r := range out.Responses {
		if r.Type == "error" {
			return nil, nil, fmt.Errorf("solver JS (%s): %s", reqs[i].Type, r.Error)
		}
		dst := nRes
		if reqs[i].Type == "sig" {
			dst = sigRes
		}
		for k, v := range r.Data {
			dst[k] = v
		}
	}
	return nRes, sigRes, nil
}

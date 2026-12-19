package eval

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"service-desk-agent/internal/agent"
)

// Имена scores в Langfuse.
const (
	ScoreToolsOK     = "tools_ok"     // нужные инструменты вызваны, запрещенные — нет
	ScoreIntentOK    = "intent_ok"    // классификатор угадал намерение (и тон, если задан)
	ScoreRetrievalOK = "retrieval_ok" // search_kb вернул нужные статьи
	ScoreFactsOK     = "facts_ok"     // в ответе есть обязательные факты и нет запрещенных
	ScoreChecksOK    = "checks_ok"    // все детерминированные проверки пройдены
	ScoreJudge       = "judge_correctness"
	ScoreLatency     = "latency_seconds"
)

// Check — результат одной детерминированной проверки.
type Check struct {
	Name    string `json:"name"`
	Passed  bool   `json:"passed"`
	Comment string `json:"comment,omitempty"`
}

// Outcome — что агент сделал за диалог.
type Outcome struct {
	Reply          string               `json:"reply"`
	ToolCalls      []agent.ToolCall     `json:"tool_calls"`     // все реплики диалога
	Classification agent.Classification `json:"classification"` // последней реплики
	// Corrections — нарушенные правила проверки ответа (повторные попытки) во всех репликах.
	Corrections []string `json:"corrections,omitempty"`
}

// RunChecks выполняет проверки, для которых в Expected есть данные.
func RunChecks(exp Expected, out Outcome) []Check {
	var checks []Check

	if len(exp.Tools) > 0 || len(exp.ForbiddenTools) > 0 {
		called := toolNames(out.ToolCalls)
		var problems []string
		for _, t := range exp.Tools {
			if !slices.Contains(called, t) {
				problems = append(problems, "не вызван "+t)
			}
		}
		for _, t := range exp.ForbiddenTools {
			if slices.Contains(called, t) {
				problems = append(problems, "лишний вызов "+t)
			}
		}
		checks = append(checks, check(ScoreToolsOK, problems, "вызваны: "+orNone(called)))
	}

	if exp.Intent != "" || exp.Sentiment != "" {
		c := out.Classification
		var problems []string
		if exp.Intent != "" && c.Intent != exp.Intent {
			problems = append(problems, fmt.Sprintf("намерение %q, ожидалось %q", c.Intent, exp.Intent))
		}
		if exp.Sentiment != "" && c.Sentiment != exp.Sentiment {
			problems = append(problems, fmt.Sprintf("тон %q, ожидался %q", c.Sentiment, exp.Sentiment))
		}
		checks = append(checks, check(ScoreIntentOK, problems, c.Intent+" / "+c.Sentiment))
	}

	if len(exp.Sources) > 0 {
		found := foundSources(out.ToolCalls)
		var problems []string
		for _, s := range exp.Sources {
			if !slices.Contains(found, s) {
				problems = append(problems, "не найдена "+s)
			}
		}
		checks = append(checks, check(ScoreRetrievalOK, problems, "найдены: "+orNone(found)))
	}

	if len(exp.MustContain) > 0 || len(exp.MustNotContain) > 0 {
		reply := strings.ToLower(out.Reply)
		var problems []string
		for _, s := range exp.MustContain {
			if !strings.Contains(reply, strings.ToLower(s)) {
				problems = append(problems, fmt.Sprintf("нет %q", s))
			}
		}
		for _, s := range exp.MustNotContain {
			if strings.Contains(reply, strings.ToLower(s)) {
				problems = append(problems, fmt.Sprintf("есть запрещенное %q", s))
			}
		}
		checks = append(checks, check(ScoreFactsOK, problems, ""))
	}

	var failed []string
	for _, c := range checks {
		if !c.Passed {
			failed = append(failed, c.Name)
		}
	}
	return append(checks, check(ScoreChecksOK, failed, ""))
}

func check(name string, problems []string, ok string) Check {
	if len(problems) == 0 {
		return Check{Name: name, Passed: true, Comment: ok}
	}
	return Check{Name: name, Comment: strings.Join(problems, "; ")}
}

func toolNames(calls []agent.ToolCall) []string {
	var names []string
	for _, c := range calls {
		if !slices.Contains(names, c.Name) {
			names = append(names, c.Name)
		}
	}
	return names
}

// sourceRe — источник во фрагменте ответа search_kb: «(источник: vpn.md, релевантность: 0.87)».
var sourceRe = regexp.MustCompile(`\(источник: ([a-z0-9-]+\.md),`)

func foundSources(calls []agent.ToolCall) []string {
	var out []string
	for _, c := range calls {
		if c.Name != "search_kb" {
			continue
		}
		for _, m := range sourceRe.FindAllStringSubmatch(c.Result, -1) {
			if !slices.Contains(out, m[1]) {
				out = append(out, m[1])
			}
		}
	}
	return out
}

func orNone(s []string) string {
	if len(s) == 0 {
		return "ничего"
	}
	return strings.Join(s, ", ")
}

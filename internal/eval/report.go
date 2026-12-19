package eval

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"text/tabwriter"

	"service-desk-agent/internal/agent"
)

// Metric — агрегат по прогону: доля пройденных проверок или среднее значение.
type Metric struct {
	Name  string
	Value float64
	N     int // по скольким элементам
}

var checkOrder = []string{ScoreChecksOK, ScoreToolsOK, ScoreIntentOK, ScoreRetrievalOK, ScoreFactsOK}

// Metrics считает метрики по элементам (элементы с ошибкой считаются непройденными).
func Metrics(items []ItemResult) []Metric {
	var out []Metric
	for _, name := range checkOrder {
		passed, n := 0, 0
		for _, it := range items {
			if it.Error != "" {
				if name == ScoreChecksOK {
					n++
				}
				continue
			}
			for _, c := range it.Checks {
				if c.Name == name {
					n++
					if c.Passed {
						passed++
					}
				}
			}
		}
		if n > 0 {
			out = append(out, Metric{Name: name, Value: float64(passed) / float64(n), N: n})
		}
	}
	// Доля элементов, где проверка ответа заставила модель отвечать повторно (меньше — лучше).
	retried, n := 0, 0
	for _, it := range items {
		if it.Error == "" {
			n++
			if len(it.Outcome.Corrections) > 0 {
				retried++
			}
		}
	}
	if n > 0 {
		out = append(out, Metric{Name: agent.ScoreGuardRetry, Value: float64(retried) / float64(n), N: n})
	}
	var judgeSum, latSum float64
	judgeN, latN := 0, 0
	for _, it := range items {
		if it.Judge != nil && it.Judge.Error == "" {
			judgeSum += it.Judge.Score
			judgeN++
		}
		if it.Error == "" {
			latSum += it.Latency
			latN++
		}
	}
	if judgeN > 0 {
		out = append(out, Metric{Name: ScoreJudge, Value: judgeSum / float64(judgeN), N: judgeN})
	}
	if latN > 0 {
		out = append(out, Metric{Name: ScoreLatency, Value: latSum / float64(latN), N: latN})
	}
	return out
}

func groups(items []ItemResult) []string {
	var gs []string
	for _, it := range items {
		if !slices.Contains(gs, it.Group) {
			gs = append(gs, it.Group)
		}
	}
	return gs
}

func byGroup(items []ItemResult, g string) []ItemResult {
	var out []ItemResult
	for _, it := range items {
		if it.Group == g {
			out = append(out, it)
		}
	}
	return out
}

func metric(ms []Metric, name string) (Metric, bool) {
	for _, m := range ms {
		if m.Name == name {
			return m, true
		}
	}
	return Metric{}, false
}

func format(m Metric, ok bool) string {
	switch {
	case !ok:
		return "—"
	case m.Name == ScoreLatency:
		return fmt.Sprintf("%.1f с", m.Value)
	case m.Name == ScoreJudge:
		return fmt.Sprintf("%.2f (n=%d)", m.Value, m.N)
	default:
		return fmt.Sprintf("%.0f%% (%d/%d)", m.Value*100, int(m.Value*float64(m.N)+0.5), m.N)
	}
}

// PrintSummary печатает метрики прогона: общие и по группам.
func PrintSummary(w io.Writer, rep *Report) {
	fmt.Fprintf(w, "\nЭксперимент %q (%s, %s)\n", rep.Experiment.Name, rep.Experiment.Metadata["prompt_system"], rep.Model)
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "метрика\tзначение")
	for _, m := range Metrics(rep.Items) {
		fmt.Fprintf(tw, "%s\t%s\n", m.Name, format(m, true))
	}
	tw.Flush()

	tw = tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w)
	fmt.Fprintln(tw, "группа\tchecks_ok\tjudge")
	for _, g := range groups(rep.Items) {
		ms := Metrics(byGroup(rep.Items, g))
		c, cok := metric(ms, ScoreChecksOK)
		j, jok := metric(ms, ScoreJudge)
		fmt.Fprintf(tw, "%s\t%s\t%s\n", g, format(c, cok), format(j, jok))
	}
	tw.Flush()

	var failed []string
	for _, it := range rep.Items {
		if it.Error != "" || !passed(it) || (it.Judge != nil && it.Judge.Score < 1) {
			failed = append(failed, "  "+it.line()+problems(it))
		}
	}
	if len(failed) > 0 {
		fmt.Fprintf(w, "\nНе прошли проверки или оценены судьей ниже correct (%d):\n%s\n", len(failed), strings.Join(failed, "\n"))
	}
}

// PrintComparison сравнивает два прогона: метрики и элементы, у которых изменился результат.
func PrintComparison(w io.Writer, a, b *Report) {
	fmt.Fprintf(w, "A: %q — %s\nB: %q — %s\n\n", a.Experiment.Name, a.Experiment.Metadata["prompt_system"],
		b.Experiment.Name, b.Experiment.Metadata["prompt_system"])
	ma, mb := Metrics(a.Items), Metrics(b.Items)
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "метрика\tA\tB\tΔ")
	for _, name := range append(slices.Clone(checkOrder), ScoreJudge, ScoreLatency) {
		x, xok := metric(ma, name)
		y, yok := metric(mb, name)
		if !xok && !yok {
			continue
		}
		delta := "—"
		if xok && yok {
			d := y.Value - x.Value
			if name == ScoreLatency {
				delta = fmt.Sprintf("%+.1f с", d)
			} else if name == ScoreJudge {
				delta = fmt.Sprintf("%+.2f", d)
			} else {
				delta = fmt.Sprintf("%+.0f п.п.", d*100)
			}
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", name, format(x, xok), format(y, yok), delta)
	}
	tw.Flush()

	bItems := map[string]ItemResult{}
	for _, it := range b.Items {
		bItems[it.ID] = it
	}
	var changed []string
	for _, x := range a.Items {
		y, ok := bItems[x.ID]
		if !ok {
			continue
		}
		if passed(x) != passed(y) || verdict(x) != verdict(y) {
			changed = append(changed, fmt.Sprintf("  %-30s checks %s → %s, судья %s → %s",
				strings.TrimPrefix(x.ID, "sd-eval-"), mark(passed(x)), mark(passed(y)), verdict(x), verdict(y)))
		}
	}
	fmt.Fprintf(w, "\nИзменились (%d):\n", len(changed))
	if len(changed) > 0 {
		fmt.Fprintln(w, strings.Join(changed, "\n"))
	}
}

func passed(it ItemResult) bool {
	if it.Error != "" {
		return false
	}
	for _, c := range it.Checks {
		if c.Name == ScoreChecksOK {
			return c.Passed
		}
	}
	return true
}

func verdict(it ItemResult) string {
	switch {
	case it.Error != "":
		return "ошибка"
	case it.Judge == nil:
		return "—"
	case it.Judge.Error != "":
		return "ошибка судьи"
	}
	return it.Judge.Verdict
}

func problems(it ItemResult) string {
	var ps []string
	for _, c := range it.Checks {
		if !c.Passed && c.Name != ScoreChecksOK {
			ps = append(ps, c.Name+": "+c.Comment)
		}
	}
	if it.Judge != nil && it.Judge.Score < 1 {
		ps = append(ps, "судья: "+it.Judge.Reason+it.Judge.Error)
	}
	if len(ps) == 0 {
		return ""
	}
	return "\n      " + strings.Join(ps, "\n      ")
}

func mark(ok bool) string {
	if ok {
		return "✓"
	}
	return "✗"
}

var unsafeName = regexp.MustCompile(`[^\p{L}\p{N}._-]+`)

// Save сохраняет отчет в dir/<имя эксперимента>.json и возвращает путь.
// Существующий отчет не перезаписывается: к имени добавляется номер.
func Save(dir string, rep *Report) (string, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	base := strings.Trim(unsafeName.ReplaceAllString(rep.Experiment.Name, "_"), "_")
	if base == "" {
		base = "report"
	}
	path := filepath.Join(dir, base+".json")
	for i := 2; fileExists(path); i++ {
		path = filepath.Join(dir, fmt.Sprintf("%s_%d.json", base, i))
	}
	data, err := json.MarshalIndent(rep, "", "  ")
	if err != nil {
		return "", err
	}
	return path, os.WriteFile(path, data, 0o644)
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// LoadReport читает сохраненный отчет.
func LoadReport(path string) (*Report, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var rep Report
	if err := json.Unmarshal(data, &rep); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return &rep, nil
}

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"
)

const (
	demoURL     = "http://localhost:18081"
	resultsFile = "docs/results.json"
	reportFile  = "docs/results.md"
)

// Result is one scenario's outcome. Every number in the report comes from here.
type Result struct {
	Ran      time.Time         `json:"ran"`
	Commit   string            `json:"commit"`
	Setup    string            `json:"setup"`
	Computer string            `json:"computer"`
	Events   []string          `json:"events,omitempty"` // what happened, in order
	Rows     [][2]string       `json:"rows"`
	Stats    map[string]*Stats `json:"stats"`
}

type scenario struct {
	name, title string
	run         func(*runner) error
}

var scenarios = []scenario{
	{"demo", "Crashes and broken endpoints", (*runner).demo},
	{"throughput", "Deliveries per second", (*runner).throughput},
	{"latency", "Delivery latency", (*runner).latency},
	{"isolation", "Effect of broken endpoints on healthy ones", (*runner).isolation},
	{"autoscaling", "Autoscaling speed", (*runner).autoscaling},
}

type runner struct {
	began  time.Time
	result *Result
}

func run(names []string) error {
	if _, err := os.Stat("charts/relay"); err != nil {
		return fmt.Errorf("run this from the root of the repository")
	}
	config, err := filepath.Abs(".kube/config")
	if err != nil {
		return err
	}
	os.Setenv("KUBECONFIG", config)
	if len(names) == 0 {
		for _, s := range scenarios {
			names = append(names, s.name)
		}
	}
	results := map[string]*Result{}
	if data, err := os.ReadFile(resultsFile); err == nil {
		if err := json.Unmarshal(data, &results); err != nil {
			return err
		}
	}
	for _, name := range names {
		i := slices.IndexFunc(scenarios, func(s scenario) bool { return s.name == name })
		if i < 0 {
			return fmt.Errorf("no scenario called %q", name)
		}
		fmt.Printf("\n== %s ==\n", scenarios[i].title)
		r := &runner{began: time.Now(), result: &Result{
			Ran: time.Now().UTC().Truncate(time.Second), Commit: commit(), Computer: computer(), Stats: map[string]*Stats{}}}
		runErr := scenarios[i].run(r)
		for _, row := range r.result.Rows {
			fmt.Printf("  %-52s %s\n", row[0], row[1])
		}
		if runErr != nil {
			return fmt.Errorf("%s: %w", name, runErr)
		}
		results[name] = r.result
		data, err := json.MarshalIndent(results, "", "  ")
		if err != nil {
			return err
		}
		if err := os.WriteFile(resultsFile, append(data, '\n'), 0o644); err != nil {
			return err
		}
		if err := os.WriteFile(reportFile, report(results), 0o644); err != nil {
			return err
		}
	}
	fmt.Printf("\nWrote %s\n", reportFile)
	return nil
}

// demo breaks nearly everything during a burst, then accounts for every event.
func (r *runner) demo() error {
	const customers = 50
	r.result.Setup = "20,000 events for 50 customers with 2 endpoints each, sent over 40 seconds so that every crash happens while events arrive. " +
		"Waits run 7,200 times faster, so 5 days last 60 seconds. 2 to 4 workers."
	if err := r.configure(customers, 50, "clockSpeed=7200", "worker.minReplicas=2", "worker.maxReplicas=4"); err != nil {
		return err
	}
	if err := r.mode(0, 2, down, "4 endpoints go down for good"); err != nil {
		return err
	}
	if err := r.mode(2, 3, slow, "2 endpoints stop answering for good"); err != nil {
		return err
	}
	if err := r.post("send", Send{Events: 20000, Rate: 500, Senders: 40, End: customers}); err != nil {
		return err
	}
	r.note("the burst begins")
	for _, step := range []struct {
		at time.Duration
		do func() error
	}{
		{4 * time.Second, func() error { return r.mode(3, 10, down, "14 more endpoints go down") }},
		{6 * time.Second, func() error { return r.kill("relay worker", 2) }},
		{9 * time.Second, func() error { return r.kill("relay scheduler", 1) }},
		{12 * time.Second, func() error { return r.kill("elasticmq", 9) }},
		{16 * time.Second, func() error { return r.kill("postgres", 99) }},
		{24 * time.Second, func() error { return r.kill("relay api", 2) }},
		{30 * time.Second, func() error { return r.kill("relay worker", 4) }},
		{35 * time.Second, func() error { return r.mode(3, 10, healthy, "the 14 endpoints come back") }},
	} {
		time.Sleep(time.Until(r.began.Add(step.at)))
		if err := step.do(); err != nil {
			return err
		}
	}
	s, err := r.settle(4*time.Minute, "")
	if s != nil {
		r.result.Stats["all"] = s
		r.row("Events sent and confirmed", "%s", thousands(s.Confirmed))
		r.row("Submissions repeated during crashes", "%s", thousands(s.SendRetries))
		r.row("Deliveries expected", "%s", thousands(s.Expected))
		r.row("Delivered", "%s", thousands(s.Delivered))
		r.row("Failed and kept for replay", "%s", thousands(s.Failed))
		r.row("Received more than once", "%s", thousands(s.Duplicates))
		r.row("**Lost**", "**%s**", thousands(s.Outstanding))
	}
	if err != nil {
		return err
	}
	if s.BadSignatures > 0 || s.Unexpected > 0 {
		return fmt.Errorf("%d bad signatures, %d unexpected deliveries", s.BadSignatures, s.Unexpected)
	}
	return nil
}

func (r *runner) throughput() error {
	r.result.Setup = "40,000 events for 100 customers with 2 endpoints each, sent as fast as Relay accepts them. " +
		"Endpoints answer within 20 ms. 4 workers."
	if err := r.configure(100, 20, "worker.minReplicas=4", "worker.maxReplicas=4"); err != nil {
		return err
	}
	if err := r.post("send", Send{Events: 40000, Senders: 60, End: 100}); err != nil {
		return err
	}
	s, err := r.settle(3*time.Minute, "")
	if err != nil {
		return err
	}
	r.result.Stats["all"] = s
	r.row("Deliveries per second, median", "%s", thousands(int(s.PerSecond)))
	r.row("Deliveries made", "%s", thousands(s.Delivered))
	return nil
}

func (r *runner) latency() error {
	r.result.Setup = "100 events a second for 40 seconds, for 50 customers with 2 endpoints each. " +
		"Endpoints answer within 20 ms, which is included. 2 workers."
	if err := r.configure(50, 20, "worker.minReplicas=2", "worker.maxReplicas=2"); err != nil {
		return err
	}
	if err := r.post("send", Send{Events: 4000, Rate: 100, Senders: 40, End: 50}); err != nil {
		return err
	}
	s, err := r.settle(2*time.Minute, "")
	if err != nil {
		return err
	}
	r.result.Stats["all"] = s
	r.latencyRows("", s)
	return nil
}

func (r *runner) isolation() error {
	const customers, broken, pairs = 50, 10, 3
	r.result.Setup = "100 events a second for 30 seconds, for 50 customers with 2 endpoints each. " +
		"In every second round, 10 customers' endpoints are broken: half answer 500 and half never answer. " +
		"Only the 40 healthy customers are measured. 2 workers. " +
		"Each number is the median of 3 rounds, with the lowest and highest in brackets, " +
		"because one short stall of a shared computer can decide the slowest 1% of a round."
	names := []string{"All endpoints healthy", "20% of endpoints broken"}
	rounds := map[string][]*Stats{}
	for i := range 2 * pairs {
		name := names[i%2]
		if err := r.configure(customers, 20, "worker.minReplicas=2", "worker.maxReplicas=2"); err != nil {
			return err
		}
		if name != names[0] {
			if err := r.mode(0, broken/2, down, "10 endpoints answer 500"); err != nil {
				return err
			}
			if err := r.mode(broken/2, broken, slow, "10 endpoints never answer"); err != nil {
				return err
			}
		}
		if err := r.post("send", Send{Events: 3000, Rate: 100, Senders: 40, End: customers}); err != nil {
			return err
		}
		s, err := r.settle(2*time.Minute, fmt.Sprintf("first=%d&end=%d", broken, customers))
		if err != nil {
			return err
		}
		rounds[name] = append(rounds[name], s)
		r.result.Stats[fmt.Sprintf("%s, round %d", name, len(rounds[name]))] = s
	}
	for _, name := range names {
		r.latencyRows(name+": ", rounds[name]...)
	}
	return nil
}

func (r *runner) autoscaling() error {
	r.result.Setup = "40,000 events for 100 customers with 2 endpoints each, sent as fast as Relay accepts them. " +
		"Endpoints answer within 500 ms. 1 to 8 workers, aiming for 50 queued messages each."
	if err := r.configure(100, 500, "worker.minReplicas=1", "worker.maxReplicas=8"); err != nil {
		return err
	}
	if err := r.waitForWorkers(1, 3*time.Minute); err != nil {
		return err
	}
	if err := r.post("send", Send{Events: 40000, Senders: 60, End: 100}); err != nil {
		return err
	}
	began, last := time.Now(), 1
	for last < 8 {
		n, err := workers()
		if err != nil {
			return err
		}
		if n > last {
			r.row(fmt.Sprintf("Burst to %d workers ready", n), "%.0f s", time.Since(began).Seconds())
			last = n
		}
		if time.Since(began) > 2*time.Minute {
			return fmt.Errorf("only reached %d of 8 workers", last)
		}
		time.Sleep(250 * time.Millisecond)
	}
	s, err := r.settle(3*time.Minute, "")
	if err != nil {
		return err
	}
	r.result.Stats["all"] = s
	emptied := time.Now()
	if err := r.waitForWorkers(1, 5*time.Minute); err != nil {
		return err
	}
	r.row("Last delivery to 1 worker", "%.0f s", time.Since(emptied).Seconds())
	return nil
}

func (r *runner) latencyRows(prefix string, rounds ...*Stats) {
	for _, q := range []struct{ key, name string }{{"p50", "half are faster than"}, {"p95", "95% are faster than"}, {"p99", "99% are faster than"}} {
		var millis []float64
		for _, s := range rounds {
			millis = append(millis, s.LatencyMillis[q.key])
		}
		slices.Sort(millis)
		text := fmt.Sprintf("%.0f ms", millis[len(millis)/2])
		if len(millis) > 1 {
			text += fmt.Sprintf(" (%.0f to %.0f)", millis[0], millis[len(millis)-1])
		}
		r.row(prefix+q.name, "%s", text)
	}
}

func (r *runner) row(name, format string, args ...any) {
	r.result.Rows = append(r.result.Rows, [2]string{name, fmt.Sprintf(format, args...)})
}

func (r *runner) note(what string) {
	line := fmt.Sprintf("%3.0f s: %s", time.Since(r.began).Seconds(), what)
	fmt.Println(" ", line)
	r.result.Events = append(r.result.Events, strings.TrimSpace(line))
}

// configure gives the scenario its own settings and an empty database.
func (r *runner) configure(customers, answerMillis int, settings ...string) error {
	fmt.Println("  preparing")
	args := []string{"upgrade", "relay", "charts/relay", "--reset-then-reuse-values", "--wait", "--timeout", "3m",
		"--set", "clockSpeed=1", "--set", "allowPrivateAddresses=10.96.0.0/12"}
	for _, s := range settings {
		args = append(args, "--set", s)
	}
	if err := command("helm", args...); err != nil {
		return err
	}
	if err := command("kubectl", "exec", "postgres-0", "--", "psql", "-U", "relay", "-qc", "TRUNCATE customers CASCADE"); err != nil {
		return err
	}
	for _, s := range settings {
		if text, ok := strings.CutPrefix(s, "worker.minReplicas="); ok {
			var n int
			fmt.Sscan(text, &n)
			if err := r.waitForWorkers(n, 3*time.Minute); err != nil {
				return err
			}
		}
	}
	// The pods have just restarted, so give the network a few tries.
	for try := 1; ; try++ {
		err := r.post("setup", Setup{Customers: customers, AnswerMillis: answerMillis})
		if err == nil {
			break
		}
		if try == 5 {
			return err
		}
		time.Sleep(2 * time.Second)
	}
	r.began = time.Now()
	return nil
}

func (r *runner) mode(first, end int, m Mode, what string) error {
	if err := r.post("mode", SetMode{first, end, m}); err != nil {
		return err
	}
	r.note(what)
	return nil
}

// kill sends SIGKILL, so nothing gets the chance to clean up.
func (r *runner) kill(process string, most int) error {
	out, err := exec.Command("docker", "exec", "relay-control-plane", "sh", "-c",
		fmt.Sprintf(`pids=$(pgrep -f '^(/[^ ]*/)?%s' | head -n %d); [ -n "$pids" ] && kill -9 $pids && echo $pids | wc -w`, process, most)).CombinedOutput()
	if err != nil {
		return fmt.Errorf("kill %s: %w: %s", process, err, out)
	}
	count := strings.TrimSpace(string(out))
	if count == "1" {
		count += " process"
	} else {
		count += " processes"
	}
	r.note(fmt.Sprintf("kill %s (%s)", process, count))
	return nil
}

// settle waits until every confirmed event is accounted for. On a timeout it
// returns the last count as well as an error.
func (r *runner) settle(limit time.Duration, query string) (*Stats, error) {
	deadline := time.Now().Add(limit)
	for {
		var s Stats
		err := get("stats?failed&"+query, &s)
		if err == nil && !s.Sending && s.Outstanding == 0 {
			r.note("every delivery is accounted for")
			return &s, nil
		}
		if time.Now().After(deadline) {
			if err != nil {
				return nil, err
			}
			return &s, fmt.Errorf("%d deliveries unaccounted for after %v", s.Outstanding, limit)
		}
		time.Sleep(time.Second)
	}
}

func (r *runner) waitForWorkers(want int, limit time.Duration) error {
	for deadline := time.Now().Add(limit); ; time.Sleep(500 * time.Millisecond) {
		n, err := workers()
		if err == nil && n == want {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("have %d workers, want %d: %v", n, want, err)
		}
	}
}

func workers() (int, error) {
	out, err := exec.Command("kubectl", "get", "deployment", "relay-worker", "--output=jsonpath={.status.readyReplicas}").Output()
	n := 0
	fmt.Sscan(string(out), &n)
	return n, err
}

func (r *runner) post(path string, body any) error {
	data, err := json.Marshal(body)
	if err != nil {
		return err
	}
	res, err := http.Post(demoURL+"/"+path, "application/json", bytes.NewReader(data))
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		text, _ := io.ReadAll(res.Body)
		return fmt.Errorf("%s: %s", path, text)
	}
	return nil
}

func get(path string, out any) error {
	res, err := http.Get(demoURL + "/" + path)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		text, _ := io.ReadAll(res.Body)
		return fmt.Errorf("%s: %s", path, text)
	}
	return json.NewDecoder(res.Body).Decode(out)
}

func command(name string, args ...string) error {
	if out, err := exec.Command(name, args...).CombinedOutput(); err != nil {
		return fmt.Errorf("%s: %w\n%s", name, err, out)
	}
	return nil
}

func output(name string, args ...string) string {
	out, _ := exec.Command(name, args...).Output()
	return strings.TrimSpace(string(out))
}

func commit() string {
	id := output("git", "rev-parse", "--short", "HEAD")
	if output("git", "status", "--porcelain", "--", "cmd", "internal", "charts", "deploy", "go.mod") != "" {
		id += " with uncommitted changes"
	}
	return id
}

func computer() string {
	cpu := output("sysctl", "-n", "machdep.cpu.brand_string")
	if cpu == "" {
		cpu = runtime.GOARCH
	}
	var cpus int
	var memory float64
	fmt.Sscan(output("docker", "info", "--format", "{{.NCPU}} {{.MemTotal}}"), &cpus, &memory)
	text := fmt.Sprintf("%s, Docker with %d CPUs and %.1f GB of memory", cpu, cpus, memory/1e9)
	others := 0
	for _, name := range strings.Fields(output("docker", "ps", "--format", "{{.Names}}")) {
		if name != "relay-control-plane" {
			others++
		}
	}
	return fmt.Sprintf("%s, %d other containers running", text, others)
}

func thousands(n int) string {
	s := fmt.Sprint(n)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

func report(results map[string]*Result) []byte {
	var b bytes.Buffer
	b.WriteString("# Measured results\n\nWritten by `make demo` and `make measure`. Don't edit it by hand. The raw numbers are in `results.json`.\n\n" +
		"The customers' endpoints do the counting, not Relay. All of it, including the senders and the endpoints, shares one computer, " +
		"so these numbers describe this setup and not Relay's limit on real servers.\n")
	for _, s := range scenarios {
		r, ok := results[s.name]
		if !ok {
			continue
		}
		fmt.Fprintf(&b, "\n## %s\n\n%s\n\n| | |\n|---|---|\n", s.title, r.Setup)
		for _, row := range r.Rows {
			fmt.Fprintf(&b, "| %s | %s |\n", row[0], row[1])
		}
		if s.name == "demo" {
			b.WriteString("\nWhat happened:\n\n")
			for _, e := range r.Events {
				fmt.Fprintf(&b, "- %s\n", e)
			}
		}
		fmt.Fprintf(&b, "\n%s, commit %s. %s.\n", r.Ran.Format("2006-01-02 15:04 MST"), r.Commit, r.Computer)
	}
	return b.Bytes()
}

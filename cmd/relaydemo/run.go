package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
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
	// Busy is what each round kept busy, where that was measured.
	Busy map[string]map[string]float64 `json:"busy,omitempty"`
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
	{"slow", "Effect of many slow endpoints on healthy ones", (*runner).slowEndpoints},
	{"memory", "Memory of a worker with every slot in use", (*runner).memory},
	{"autoscaling", "Autoscaling speed", (*runner).autoscaling},
}

type runner struct {
	began  time.Time
	result *Result
}

// acting is shared by everything a run does to Relay. When the run ends or is
// stopped, what it was doing finishes first, and it can't do anything more.
var acting sync.RWMutex

// run always puts Relay back to its safe settings, also when it fails or is
// stopped with Ctrl-C.
func run(names []string) (err error) {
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
	signal.Ignore(syscall.SIGPIPE) // the reset must run even when nobody can read the output
	stopped := make(chan os.Signal, 1)
	signal.Notify(stopped, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	finished, halted := make(chan error, 1), false
	go func() { finished <- runAll(names) }()
	select {
	case err = <-finished:
	case <-stopped:
		err, halted = errors.New("stopped"), true
	}
	fmt.Println("\nputting back the normal settings")
	acting.Lock() // kept until the program ends
	// In its own process group, a second Ctrl-C doesn't reach it.
	reset := exec.Command("scripts/reset.sh")
	reset.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	out, resetErr := reset.CombinedOutput()
	if resetErr != nil {
		resetErr = fmt.Errorf("could not put back the normal settings, run `make up`: %w\n%s", resetErr, out)
	}
	if halted {
		// The demo program in the cluster would go on sending its burst.
		if out, err := exec.Command("kubectl", "rollout", "restart", "deployment/demo").CombinedOutput(); err != nil {
			resetErr = errors.Join(resetErr, fmt.Errorf("stop the burst: %w\n%s", err, out))
		}
	}
	return errors.Join(err, resetErr)
}

func runAll(names []string) error {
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
		{9 * time.Second, func() error { return r.kill("relay scheduler", 2) }},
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
	const rounds, workers, perWorker = 3, 4, 200
	r.result.Setup = "40,000 events for 100 customers with 2 endpoints each, sent as fast as Relay accepts them. " +
		"Endpoints answer within 20 ms. 4 workers. " +
		"Each number is the median of 3 rounds, with the lowest and highest in brackets. " +
		"The other rows show what was busy and what was waiting during the rounds. " +
		"Postgres counts its empty tables just before each round, which is the worst case for its query plans."
	var perSecond, cpus, postgres, scheduler, slots, queued, slow []float64
	steps := []string{"receive", "claim", "delete"}
	pickup := map[string][]float64{}
	r.result.Busy = map[string]map[string]float64{}
	for i := range rounds {
		if err := r.configure(100, 20, "worker.minReplicas=4", "worker.maxReplicas=4"); err != nil {
			return err
		}
		before, err := readUsage()
		if err != nil {
			return err
		}
		// Reading took a few idle seconds, which are not part of the run.
		idle := time.Since(before.at)
		if err := r.post("send", Send{Events: 40000, Senders: 60, End: 100}); err != nil {
			return err
		}
		s, err := r.settle(3*time.Minute, "")
		if err != nil {
			return err
		}
		after, err := readUsage()
		if err != nil {
			return err
		}
		took := (after.at.Sub(before.at) - idle).Seconds()
		sending, err := prometheus(fmt.Sprintf("avg_over_time(sum(relay_worker_sending{slots='quick'})[%.0fs:5s])", took))
		if err != nil {
			return err
		}
		inQueue, err := prometheus(fmt.Sprintf(`avg_over_time(max(relay_deliveries{state="queued"})[%.0fs:5s])`, took))
		if err != nil {
			return err
		}
		// The middle half only: before the burst, a worker's pickup includes
		// waiting for the first message.
		name := fmt.Sprintf("round %d", i+1)
		busy := map[string]float64{}
		for _, step := range steps {
			share, err := prometheus(fmt.Sprintf(`sum(rate(relay_worker_pickup_seconds_sum{step=%q}[%.0fs] offset %.0fs))`, step, took/2, took/4+time.Since(after.at).Seconds()))
			if err != nil {
				return err
			}
			busy["pickup_"+step+"_percent"] = 100 * share / workers
			pickup[step] = append(pickup[step], 100*share/workers)
		}
		busy["cpus"] = (after.cpus - before.cpus) / took
		busy["postgres_cpus"] = (after.postgres - before.postgres) / took
		r.result.Busy[name] = busy
		r.result.Stats[name] = s
		perSecond = append(perSecond, s.PerSecond)
		cpus = append(cpus, busy["cpus"])
		postgres = append(postgres, busy["postgres_cpus"])
		scheduler = append(scheduler, (after.scheduler-before.scheduler)/took)
		slots = append(slots, 100*sending/(workers*perWorker))
		queued = append(queued, inQueue)
		n, err := tookASecond()
		if err != nil {
			return err
		}
		busy["slow_endpoints"] = float64(n)
		slow = append(slow, float64(n))
	}
	r.row("Deliveries per second", "%s", spread(perSecond, "%.0f", ""))
	r.row("CPUs in use, all of Docker", "%s", spread(cpus, "%.1f", fmt.Sprintf(" of %s", output("docker", "info", "--format", "{{.NCPU}}"))))
	r.row("CPUs in use, Postgres", "%s", spread(postgres, "%.1f", ""))
	r.row("Schedulers working, of 2", "%s", spread(scheduler, "%.1f", ""))
	r.row("Messages waiting in the queue, of at most 1,000", "%s", spread(queued, "%.0f", ""))
	for i, what := range []string{"receiving messages from the queue", "claiming deliveries in Postgres", "deleting messages from the queue"} {
		r.row("Time each worker spent "+what+", mid-round", "%s", spread(pickup[steps[i]], "%.0f", "%"))
	}
	r.row("Quick worker slots in use", "%s", spread(slots, "%.0f", "%"))
	r.row("Endpoints taken for slow by mistake, of 200", "%s", spread(slow, "%.0f", ""))
	return nil
}

// tookASecond counts the endpoints in this round that had a request run for a
// second or more, which makes them slow. In a round of quick endpoints, each one
// is a healthy endpoint that Relay held back by mistake.
func tookASecond() (n int, err error) {
	out, err := exec.Command("kubectl", "exec", "postgres-0", "--", "psql", "-U", "relay", "-qtAc", `
		SELECT count(DISTINCT endpoint_id) FROM attempts a JOIN deliveries d ON d.id = a.delivery_id
		WHERE finished_at - started_at >= interval '1 second'`).Output()
	if err == nil {
		n, err = strconv.Atoi(strings.TrimSpace(string(out)))
	}
	return n, err
}

// usage is what has been used since the start, in seconds.
type usage struct {
	at                        time.Time
	cpus, postgres, scheduler float64
}

func readUsage() (u usage, err error) {
	u.at = time.Now()
	stat, err := exec.Command("docker", "exec", "relay-control-plane", "head", "-n1", "/proc/stat").Output()
	if err != nil {
		return u, fmt.Errorf("read CPU use: %w", err)
	}
	var user, nice, system, idle, wait, irq, soft float64
	if _, err := fmt.Sscanf(string(stat), "cpu %f %f %f %f %f %f %f", &user, &nice, &system, &idle, &wait, &irq, &soft); err != nil {
		return u, fmt.Errorf("read CPU use: %w", err)
	}
	u.cpus = (user + nice + system + irq + soft) / 100
	stat, err = exec.Command("kubectl", "exec", "postgres-0", "--", "cat", "/sys/fs/cgroup/cpu.stat").Output()
	if err != nil {
		return u, fmt.Errorf("read Postgres CPU use: %w", err)
	}
	if _, err := fmt.Sscanf(string(stat), "usage_usec %f", &u.postgres); err != nil {
		return u, fmt.Errorf("read Postgres CPU use: %w", err)
	}
	u.postgres /= 1e6
	// Prometheus looks every 5 seconds, so let it catch up.
	time.Sleep(6 * time.Second)
	u.scheduler, err = prometheus("sum(relay_scheduler_round_seconds_sum)")
	return u, err
}

// prometheus returns a query's single number.
func prometheus(query string) (float64, error) {
	res, err := http.Get("http://localhost:19090/api/v1/query?query=" + url.QueryEscape(query))
	if err != nil {
		return 0, err
	}
	defer res.Body.Close()
	var body struct {
		Data struct {
			Result []struct{ Value [2]any }
		}
	}
	if err := json.NewDecoder(res.Body).Decode(&body); err != nil {
		return 0, err
	}
	if len(body.Data.Result) != 1 {
		return 0, fmt.Errorf("Prometheus has no answer for %s", query)
	}
	text, _ := body.Data.Result[0].Value[1].(string)
	return strconv.ParseFloat(text, 64)
}

// spread formats the median, with the lowest and highest when there are more.
func spread(values []float64, format, unit string) string {
	slices.Sort(values)
	text := fmt.Sprintf(format, values[len(values)/2]) + unit
	if len(values) > 1 {
		text += fmt.Sprintf(" ("+format+" to "+format+")", values[0], values[len(values)-1])
	}
	return text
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
	const customers, broken, pairs = 50, 10, 5
	r.result.Setup = "100 events a second for 30 seconds, for 50 customers with 2 endpoints each. " +
		"In every second round, 10 customers' endpoints are broken: half answer 500 and half never answer. " +
		"Only the 40 healthy customers are measured. 2 workers. " +
		"Each number is the median of 5 rounds, with the lowest and highest in brackets, " +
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

// slowEndpoints sends the healthy customers the same events in every round.
func (r *runner) slowEndpoints() error {
	const fast, others, rounds, seconds = 40, 50, 5, 30
	const first5 = "first 5 seconds"
	r.result.Setup = "For 30 seconds, 60 events a second for 40 healthy customers and 150 a second for 50 others, " +
		"with 2 endpoints each. All answer within 20 ms, or some of the others take 5 seconds, and get more than they can take. " +
		"In the burst, the others get 500 events at once instead, which is 10 deliveries for each endpoint. " +
		"Only the 40 healthy customers are measured. 1 worker. " +
		"Each number is the median of 5 rounds, with the lowest and highest in brackets. " +
		"The rows for the first 5 seconds show what happens while Relay finds out who is slow. " +
		"The rounds with no endpoint slow do the most work, because all their deliveries finish."
	cases := []struct {
		name         string
		late         int // customers
		events, rate int // for the others
	}{
		{"No endpoint slow", 0, 150 * seconds, 150},
		{"26 endpoints slow", 13, 150 * seconds, 150},
		{"100 endpoints slow", 50, 150 * seconds, 150},
		{"Burst to 100 slow endpoints", 50, 500, 0},
	}
	all, early := map[string][]*Stats{}, map[string][]*Stats{}
	var mistaken []float64
	for i := range rounds {
		for _, c := range cases {
			if err := r.configure(fast+others, 20, "worker.minReplicas=1", "worker.maxReplicas=1"); err != nil {
				return err
			}
			if c.late > 0 {
				if err := r.mode(fast, fast+c.late, late, c.name); err != nil {
					return err
				}
			}
			if err := r.post("send", Send{Events: 60 * seconds, Rate: 60, Senders: 30, End: fast}); err != nil {
				return err
			}
			if err := r.post("send", Send{Events: c.events, Rate: c.rate, Senders: 40, First: fast, End: fast + others}); err != nil {
				return err
			}
			healthyOnly := fmt.Sprintf("first=0&end=%d", fast)
			name := fmt.Sprintf("%s, round %d", c.name, i+1)
			s, err := r.settleCleanly(5*time.Minute, healthyOnly)
			if err != nil {
				return err
			}
			e, err := r.settleCleanly(time.Minute, healthyOnly+"&early=5s")
			if err != nil {
				return err
			}
			all[c.name], early[c.name] = append(all[c.name], s), append(early[c.name], e)
			r.result.Stats[name], r.result.Stats[name+", "+first5] = s, e
			if c.late == 0 {
				n, err := tookASecond()
				if err != nil {
					return err
				}
				mistaken = append(mistaken, float64(n))
			}
			if i == rounds-1 && c.late == others {
				// The slow deliveries must all arrive too, however long it takes.
				everyone, err := r.settleCleanly(15*time.Minute, "")
				if err != nil {
					return err
				}
				r.result.Stats[name+", slow endpoints included"] = everyone
				r.row(c.name+": deliveries lost, slow ones included", "%d of %d", everyone.Expected-everyone.Delivered, everyone.Expected)
			}
		}
	}
	r.row("No endpoint slow: endpoints taken for slow by mistake, of 180", "%s", spread(mistaken, "%.0f", ""))
	for _, c := range cases {
		r.latencyRows(c.name+": ", all[c.name]...)
		var slowest []float64
		for _, s := range all[c.name] {
			slowest = append(slowest, s.LatencyMillis["max"])
		}
		r.row(c.name+": slowest delivery", "%s", spread(slowest, "%.0f", " ms"))
		r.latencyRows(c.name+", "+first5+": ", early[c.name]...)
	}
	return nil
}

func (r *runner) memory() error {
	const customers, rounds = 250, 3
	r.result.Setup = "500 endpoints that Relay has never seen take 5 seconds to answer. Each gets one event of 250 KB, close to the largest allowed, all at once. " +
		"1 worker, started just before. Each number is the median of 3 rounds, with the lowest and highest in brackets. " +
		"The memory is the most that Linux counted for the worker, which is what its limit applies to."
	var open, peak []float64
	for range rounds {
		if err := r.configure(customers, 20, "worker.minReplicas=1", "worker.maxReplicas=1"); err != nil {
			return err
		}
		if err := r.mode(0, customers, late, "every endpoint takes 5 seconds"); err != nil {
			return err
		}
		if err := r.post("send", Send{Events: customers, Senders: 50, End: customers, Padding: 250_000}); err != nil {
			return err
		}
		pod := output("kubectl", "get", "pod", "-l", "app.kubernetes.io/component=worker", "-o", "jsonpath={.items[0].metadata.name} {.items[0].metadata.uid}")
		name, uid, _ := strings.Cut(pod, " ")
		most := 0.0
		for began := time.Now(); time.Since(began) < 20*time.Second; time.Sleep(200 * time.Millisecond) {
			sending := 0.0
			for line := range strings.Lines(output("kubectl", "get", "--raw", "/api/v1/namespaces/default/pods/"+name+":9090/proxy/metrics")) {
				if strings.HasPrefix(line, "relay_worker_sending{") {
					var n float64
					fmt.Sscan(line[strings.LastIndex(line, " ")+1:], &n)
					sending += n
				}
			}
			most = max(most, sending)
		}
		if _, err := r.settleCleanly(2*time.Minute, ""); err != nil {
			return err
		}
		if restarts := output("kubectl", "get", "pod", name, "-o", "jsonpath={.status.containerStatuses[0].restartCount}"); restarts != "0" {
			return fmt.Errorf("the worker restarted %q times", restarts)
		}
		// The worker's image has no shell, so the node reads its memory.
		var bytes float64
		text := output("docker", "exec", "relay-control-plane", "sh", "-c",
			"cat $(find /sys/fs/cgroup -type d -name '*pod"+strings.ReplaceAll(uid, "-", "_")+".slice')/memory.peak")
		if _, err := fmt.Sscan(text, &bytes); err != nil {
			return fmt.Errorf("read the worker's memory: %w", err)
		}
		open, peak = append(open, most), append(peak, bytes/(1<<20))
	}
	r.row("Requests open at once, of at most 400", "%s", spread(open, "%.0f", ""))
	r.row("Most memory used, of 512 MiB", "%s", spread(peak, "%.0f", " MiB"))
	return nil
}

// settleCleanly is settle for a scenario in which every delivery must succeed.
func (r *runner) settleCleanly(limit time.Duration, query string) (*Stats, error) {
	s, err := r.settle(limit, query)
	if err == nil && s.Failed+s.Unexpected+s.BadSignatures > 0 {
		err = fmt.Errorf("%d failed, %d unexpected and %d wrongly signed deliveries", s.Failed, s.Unexpected, s.BadSignatures)
	}
	return s, err
}

func (r *runner) autoscaling() error {
	const rounds, most = 3, 8
	r.result.Setup = "80,000 events for 100 customers with 2 endpoints each, sent as fast as Relay accepts them. " +
		"Endpoints answer within 500 ms. 1 to 8 workers, aiming for 50 queued messages each. " +
		"Each number is the median of 3 rounds, with the lowest and highest in brackets."
	var up, down []float64
	for i := range rounds {
		if err := r.configure(100, 500, "worker.minReplicas=1", fmt.Sprintf("worker.maxReplicas=%d", most)); err != nil {
			return err
		}
		if err := r.waitForWorkers(1, 3*time.Minute); err != nil {
			return err
		}
		if err := r.post("send", Send{Events: 80000, Senders: 60, End: 100}); err != nil {
			return err
		}
		began := time.Now()
		if err := r.waitForWorkers(most, 2*time.Minute); err != nil {
			return err
		}
		up = append(up, time.Since(began).Seconds())
		s, err := r.settle(4*time.Minute, "")
		if err != nil {
			return err
		}
		r.result.Stats[fmt.Sprintf("round %d", i+1)] = s
		emptied := time.Now()
		if err := r.waitForWorkers(1, 5*time.Minute); err != nil {
			return err
		}
		down = append(down, time.Since(emptied).Seconds())
	}
	r.row(fmt.Sprintf("From the burst to %d workers ready", most), "%s", spread(up, "%.0f", " s"))
	r.row("From the last delivery to 1 worker", "%s", spread(down, "%.0f", " s"))
	return nil
}

func (r *runner) latencyRows(prefix string, rounds ...*Stats) {
	for _, q := range []struct{ key, name string }{{"p50", "half are faster than"}, {"p95", "95% are faster than"}, {"p99", "99% are faster than"}} {
		var millis []float64
		for _, s := range rounds {
			millis = append(millis, s.LatencyMillis[q.key])
		}
		r.row(prefix+q.name, "%s", spread(millis, "%.0f", " ms"))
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
	// ANALYZE makes Postgres believe the tables are empty just before a burst,
	// which is the worst case for its query plans. Without it, chance decides.
	if err := command("kubectl", "exec", "postgres-0", "--", "psql", "-U", "relay", "-qc", "TRUNCATE customers CASCADE", "-c", "ANALYZE"); err != nil {
		return err
	}
	// Requests from the round before can't save their results now that their
	// endpoints are gone, and would keep trying. Deleting waits until the old
	// workers have really stopped. A rolling restart does not.
	if err := command("kubectl", "delete", "pod", "-l", "app.kubernetes.io/component=worker", "--grace-period", "1", "--timeout", "1m"); err != nil {
		return err
	}
	if err := command("kubectl", "rollout", "status", "deployment/relay-worker", "--timeout", "3m"); err != nil {
		return err
	}
	// A worker killed while it waits for messages may still be handed one, which
	// then stays hidden for 5 seconds. Its wait ends after 5 seconds too.
	time.Sleep(6 * time.Second)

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
	acting.RLock()
	defer acting.RUnlock()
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
	acting.RLock()
	defer acting.RUnlock()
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
	acting.RLock()
	defer acting.RUnlock()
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

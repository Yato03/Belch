package main

import (
	"fmt"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"belch/detector"
	"belch/executor"
	"belch/modes"
	"belch/parser"
	"belch/ui"
	"belch/wordlist"

	"flag"
)

func main() {
	reqFile := flag.String("req", "", "path to .req file (required)")
	wordlistFlag := flag.String("wordlist", "", "wordlist file(s), comma-separated for pitchfork mode")
	mode := flag.String("mode", "sniper", "attack mode: sniper, battering-ram, pitchfork")
	baseURL := flag.String("url", "", "base URL override, e.g. https://target.com")
	threads := flag.Int("threads", 1, "number of concurrent requests")
	timeout := flag.Duration("timeout", 30*time.Second, "per-request timeout")
	skipVerify := flag.Bool("skip-verify", false, "skip TLS certificate verification")
	flag.Parse()

	if *reqFile == "" || *wordlistFlag == "" {
		fmt.Fprintln(os.Stderr, "usage: fuzzer -req <file.req> -wordlist <list.txt> [options]")
		flag.PrintDefaults()
		os.Exit(1)
	}

	req, err := parser.ParseRequestFromFile(*reqFile)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error parsing request: %v\n", err)
		os.Exit(1)
	}

	raw := req.String()
	points := detector.Detect(raw)
	if len(points) == 0 {
		fmt.Fprintln(os.Stderr, "no Â§ fuzz points found â€” mark injection points with Â§ in the .req file")
		os.Exit(1)
	}

	wlPaths := strings.Split(*wordlistFlag, ",")
	wordlists := make([]*wordlist.Wordlist, 0, len(wlPaths))
	for _, p := range wlPaths {
		wl, err := wordlist.Load(strings.TrimSpace(p))
		if err != nil {
			fmt.Fprintf(os.Stderr, "error loading wordlist %q: %v\n", p, err)
			os.Exit(1)
		}
		wordlists = append(wordlists, wl)
	}

	var jobs []modes.Result
	switch strings.ToLower(*mode) {
	case "sniper":
		jobs = modes.Sniper(raw, points, wordlists[0])
	case "battering-ram":
		jobs = modes.BatteringRam(raw, points, wordlists[0])
	case "pitchfork":
		jobs = modes.Pitchfork(raw, points, wordlists)
		if jobs == nil {
			fmt.Fprintf(os.Stderr, "pitchfork: need %d wordlists (one per fuzz point), got %d\n",
				len(points), len(wordlists))
			os.Exit(1)
		}
	default:
		fmt.Fprintf(os.Stderr, "unknown mode %q â€” use sniper, battering-ram, or pitchfork\n", *mode)
		os.Exit(1)
	}

	opts := &executor.Options{
		BaseURL:    *baseURL,
		SkipVerify: *skipVerify,
		Timeout:    *timeout,
	}

	target := req.Host
	if *baseURL != "" {
		target = *baseURL
	}

	resultCh := make(chan ui.ResultMsg, len(jobs))

	go func() {
		defer close(resultCh)
		runWorkers(jobs, opts, *threads, resultCh)
	}()

	config := ui.Config{
		ReqFile:    *reqFile,
		Mode:       *mode,
		Target:     target,
		Threads:    *threads,
		SkipVerify: *skipVerify,
		Timeout:    *timeout,
	}

	m := ui.NewModel(config, len(jobs), resultCh)
	p := tea.NewProgram(m, tea.WithAltScreen(), tea.WithMouseCellMotion())
	if _, err := p.Run(); err != nil {
		fmt.Fprintln(os.Stderr, "TUI error:", err)
		os.Exit(1)
	}
}

func runWorkers(jobs []modes.Result, opts *executor.Options, threads int, out chan<- ui.ResultMsg) {
	if threads <= 1 {
		for i, job := range jobs {
			out <- execJob(i+1, job, opts)
		}
		return
	}

	type item struct {
		n   int
		job modes.Result
	}
	work := make(chan item, len(jobs))
	for i, job := range jobs {
		work <- item{i + 1, job}
	}
	close(work)

	var wg sync.WaitGroup
	for range threads {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for w := range work {
				out <- execJob(w.n, w.job, opts)
			}
		}()
	}
	wg.Wait()
}

func execJob(n int, job modes.Result, opts *executor.Options) ui.ResultMsg {
	fuzzedReq, err := parser.ParseRequestFromString(job.Request)
	if err != nil {
		return ui.ResultMsg{
			N:        n,
			Payloads: formatPayloads(job.Payloads),
			Error:    err.Error(),
		}
	}
	resp, err := executor.Execute(fuzzedReq, opts)
	if err != nil {
		return ui.ResultMsg{
			N:        n,
			Payloads: formatPayloads(job.Payloads),
			Error:    err.Error(),
		}
	}
	return ui.ResultMsg{
		N:          n,
		StatusCode: resp.StatusCode,
		Length:     resp.Length,
		Duration:   resp.Duration,
		Payloads:   formatPayloads(job.Payloads),
	}
}

func formatPayloads(payloads map[int]string) string {
	keys := make([]int, 0, len(payloads))
	for k := range payloads {
		keys = append(keys, k)
	}
	sort.Ints(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, payloads[k])
	}
	return strings.Join(parts, " | ")
}

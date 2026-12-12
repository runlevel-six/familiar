// SPDX-License-Identifier: Apache-2.0

// e05bench measures the store on the volume it runs on.
//
//	-mode commit     durable-commit latency/throughput with history preloaded,
//	                 WAL size and checkpoint time, backup and reopen time
//	-mode memory     RSS idle, after open, and per read connection
//	-mode inventory  load a synthetic inventory and time representative queries
//
// Example: e05bench -mode commit -impl ncruces -dir /data/bench -preload 100000 -n 300
package main

import (
	"context"
	"flag"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/runlevel-six/familiar/spikes/e05-storage/filestore"
	"github.com/runlevel-six/familiar/spikes/e05-storage/sqlitestore"
	"github.com/runlevel-six/familiar/spikes/e05-storage/store"
)

var (
	mode      = flag.String("mode", "commit", "commit | memory | inventory")
	impl      = flag.String("impl", "ncruces", "ncruces | modernc | file (commit mode only)")
	dir       = flag.String("dir", "", "empty directory on the volume to measure")
	preload   = flag.Int("preload", 0, "commit: audit rows of history loaded first")
	n         = flag.Int("n", 300, "commit: measured iterations (5 transactions each)")
	apps      = flag.String("apps", "100,1000,10000", "inventory: application counts (5 workloads, 2 images each)")
	fullFsync = flag.Bool("fullfsync", false, "SQLite: F_FULLFSYNC on macOS")
	ctx       = context.Background()
)

func driver() string {
	if *impl == "modernc" {
		return "sqlite"
	}
	return "sqlite3"
}

func openSQL(path string, readConns int) *sqlitestore.Store {
	s, err := sqlitestore.Open(path, sqlitestore.Options{Driver: driver(), FullFsync: *fullFsync, ReadConns: readConns})
	if err != nil {
		panic(err)
	}
	return s
}

func open() store.Store {
	if *impl == "file" {
		s, err := filestore.Open(*dir, filestore.Options{})
		if err != nil {
			panic(err)
		}
		return s
	}
	return openSQL(filepath.Join(*dir, "familiar.db"), 2)
}

// rssMiB is the current resident set (Linux /proc), or the peak (elsewhere).
func rssMiB() float64 {
	if b, err := os.ReadFile("/proc/self/statm"); err == nil {
		f := strings.Fields(string(b))
		pages, _ := strconv.ParseFloat(f[1], 64)
		return pages * float64(os.Getpagesize()) / (1 << 20)
	}
	var ru syscall.Rusage
	_ = syscall.Getrusage(syscall.RUSAGE_SELF, &ru)
	if runtime.GOOS == "darwin" {
		return float64(ru.Maxrss) / (1 << 20)
	}
	return float64(ru.Maxrss) / 1024
}

func cpuSeconds() float64 {
	var ru syscall.Rusage
	_ = syscall.Getrusage(syscall.RUSAGE_SELF, &ru)
	return float64(ru.Utime.Nano()+ru.Stime.Nano()) / 1e9
}

func dirSize(d string) int64 {
	var sz int64
	_ = filepath.Walk(d, func(_ string, fi os.FileInfo, err error) error {
		if err == nil && !fi.IsDir() {
			sz += fi.Size()
		}
		return nil
	})
	return sz
}

func pct(l []time.Duration, p float64) time.Duration {
	return l[int(p*float64(len(l)-1))].Round(time.Microsecond)
}

func main() {
	flag.Parse()
	if *dir == "" {
		fmt.Fprintln(os.Stderr, "-dir required")
		os.Exit(2)
	}
	if err := os.MkdirAll(*dir, 0o700); err != nil {
		panic(err)
	}
	fmt.Printf("env: go=%s os=%s/%s cpus=%d dir=%s\n", runtime.Version(), runtime.GOOS, runtime.GOARCH, runtime.NumCPU(), *dir)
	switch *mode {
	case "commit":
		commit()
	case "memory":
		memory()
	case "inventory":
		inventory()
	default:
		fmt.Fprintln(os.Stderr, "unknown mode")
		os.Exit(2)
	}
}

func commit() {
	s := open()
	body := `{"kind":"tool_call","actor":"exec-123","resource":"repo:app-a","decision":"allow","policy":"v3@abc"}`
	t0 := time.Now()
	if sq, ok := s.(*sqlitestore.Store); ok {
		if err := sq.PreloadAudit(ctx, *preload, body); err != nil {
			panic(err)
		}
	} else {
		for range *preload {
			if _, err := s.AppendAudit(ctx, time.Now(), body); err != nil {
				panic(err)
			}
		}
	}
	preloadDur := time.Since(t0)
	var lat []time.Duration
	timed := func(f func() error) {
		t := time.Now()
		if err := f(); err != nil {
			panic(err)
		}
		lat = append(lat, time.Since(t))
	}
	cpu0 := cpuSeconds()
	start := time.Now()
	now := time.Now()
	for i := range *n {
		id := fmt.Sprint("b", i)
		timed(func() error { return s.CreateAssignment(ctx, store.Assignment{ID: id, State: "queued", Body: "{}"}) })
		timed(func() error { _, err := s.Transition(ctx, id, 1, "queued", "running"); return err })
		timed(func() error {
			return s.PutApproval(ctx, store.Approval{ID: id, Fingerprint: "fp", ExpiresAt: now.Add(time.Hour)})
		})
		timed(func() error { return s.ConsumeApproval(ctx, id, "fp", "op-"+id, now) })
		timed(func() error { _, err := s.AppendAudit(ctx, now, body); return err })
	}
	elapsed := time.Since(start)
	cpu := cpuSeconds() - cpu0
	slices.Sort(lat)
	fmt.Printf("commit impl=%s fullfsync=%v preload=%d (%.1fs) txns=%d tps=%.0f p50=%v p90=%v p99=%v p999=%v max=%v cpu=%.2fs\n",
		*impl, *fullFsync, *preload, preloadDur.Seconds(), len(lat), float64(len(lat))/elapsed.Seconds(),
		pct(lat, 0.5), pct(lat, 0.9), pct(lat, 0.99), pct(lat, 0.999), lat[len(lat)-1].Round(time.Microsecond), cpu)

	if sq, ok := s.(*sqlitestore.Store); ok {
		st, _ := sq.Stats(ctx)
		tc := time.Now()
		busy, logp, ckpt, err := sq.Checkpoint(ctx)
		fmt.Printf("checkpoint: wal_before=%.1fMiB took=%v busy=%d log=%d checkpointed=%d err=%v\n",
			float64(st.WALBytes)/(1<<20), time.Since(tc).Round(time.Microsecond), busy, logp, ckpt, err)
	}
	bpath := filepath.Join(*dir, "backup.copy")
	tb := time.Now()
	if err := s.Backup(ctx, bpath); err != nil {
		panic(err)
	}
	backupDur := time.Since(tb)
	bfi, _ := os.Stat(bpath)
	_ = os.Remove(bpath)
	_ = s.Close()
	tr := time.Now()
	s = open()
	reopen := time.Since(tr)
	_ = s.Close()
	fmt.Printf("disk=%.1fMiB backup=%v (%.1fMiB) reopen=%v rss=%.0fMiB\n", float64(dirSize(*dir))/(1<<20),
		backupDur.Round(time.Millisecond), float64(bfi.Size())/(1<<20), reopen.Round(time.Millisecond), rssMiB())
}

func memory() {
	runtime.GC()
	base := rssMiB()
	s := openSQL(filepath.Join(*dir, "familiar.db"), 16)
	if err := s.PreloadAudit(ctx, 20000, strings.Repeat("x", 200)); err != nil {
		panic(err)
	}
	runtime.GC()
	opened := rssMiB()
	fmt.Printf("memory impl=%s: process=%.1fMiB after open+writer(1 conn)=%.1fMiB (+%.1f)\n", *impl, base, opened, opened-base)
	prev := opened
	for _, k := range []int{1, 2, 4, 8, 16} {
		release, err := s.HoldReadConns(ctx, k)
		if err != nil {
			panic(err)
		}
		runtime.GC()
		r := rssMiB()
		fmt.Printf("  holding %2d read conns: rss=%.1fMiB (+%.1f total, %.2f per conn)\n", k, r, r-opened, (r-opened)/float64(k))
		prev = r
		release()
	}
	_ = prev
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	fmt.Printf("  go heap in use %.1fMiB, sys %.1fMiB\n", float64(ms.HeapInuse)/(1<<20), float64(ms.Sys)/(1<<20))
	s.Close()
}

func inventory() {
	for _, a := range strings.Split(*apps, ",") {
		na, _ := strconv.Atoi(a)
		d := filepath.Join(*dir, "inv-"+a)
		s := openSQL(filepath.Join(d, "familiar.db"), 2)
		t0 := time.Now()
		if err := s.LoadInventory(ctx, na, 5, 2, time.Now()); err != nil {
			panic(err)
		}
		load := time.Since(t0)
		fmt.Printf("inventory impl=%s apps=%d workloads=%d load=%v disk=%.1fMiB rss=%.0fMiB\n", *impl, na, na*5,
			load.Round(time.Millisecond), float64(dirSize(d))/(1<<20), rssMiB())
		names := []string{"app_workloads_images", "apps_using_image", "namespace_mem_requests", "stale_high_criticality"}
		for _, q := range names {
			var lat []time.Duration
			rows := 0
			for range 50 {
				var arg any
				switch q {
				case "app_workloads_images":
					arg = fmt.Sprintf("app-%05d", rand.IntN(na))
				case "apps_using_image":
					arg = fmt.Sprintf("sha256:%064d", rand.IntN(na*2+1))
				case "stale_high_criticality":
					arg = time.Now().Add(-48 * time.Hour).UnixNano()
				}
				t := time.Now()
				r, err := s.RunInventoryQuery(ctx, q, arg)
				if err != nil {
					panic(err)
				}
				lat = append(lat, time.Since(t))
				rows = r
			}
			slices.Sort(lat)
			fmt.Printf("  %-24s p50=%v p99=%v rows(last)=%d\n", q, pct(lat, 0.5), pct(lat, 0.99), rows)
		}
		s.Close()
	}
}

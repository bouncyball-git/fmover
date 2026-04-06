package main

import (
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"strings"

	"golang.org/x/sys/unix"
)

const (
	conflictOverwrite = "overwrite"
	conflictSkip      = "skip"
	conflictRename    = "rename"
)

func getModTime(path string) (time.Time, error) {
	info, err := os.Stat(path)
	if err != nil {
		return time.Time{}, err
	}
	return info.ModTime(), nil
}

func getCreationTime(path string) (time.Time, error) {
	var statx unix.Statx_t
	err := unix.Statx(unix.AT_FDCWD, path, unix.AT_SYMLINK_NOFOLLOW, unix.STATX_BTIME, &statx)
	if err != nil {
		return time.Time{}, fmt.Errorf("statx %s: %w", path, err)
	}
	if statx.Mask&unix.STATX_BTIME == 0 {
		return time.Time{}, fmt.Errorf("birth time not available for %s", path)
	}
	return time.Unix(int64(statx.Btime.Sec), int64(statx.Btime.Nsec)), nil
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()

	info, err := in.Stat()
	if err != nil {
		return err
	}

	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, info.Mode())
	if err != nil {
		return err
	}

	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		os.Remove(dst)
		return err
	}
	if err := out.Close(); err != nil {
		os.Remove(dst)
		return err
	}
	return nil
}

func resolveDest(dest, conflict string) (string, bool) {
	if conflict == conflictOverwrite {
		return dest, true
	}
	if _, err := os.Stat(dest); err != nil {
		return dest, true // does not exist, proceed
	}
	if conflict == conflictSkip {
		return "", false
	}
	// rename: file.txt -> file_1.txt, file_2.txt, ...
	ext := filepath.Ext(dest)
	base := strings.TrimSuffix(dest, ext)
	for i := 1; ; i++ {
		candidate := fmt.Sprintf("%s_%d%s", base, i, ext)
		if _, err := os.Stat(candidate); err != nil {
			return candidate, true
		}
	}
}

func moveFile(src, dst string) error {
	if err := os.Rename(src, dst); err == nil {
		return nil
	}
	// cross-device fallback: copy then remove
	if err := copyFile(src, dst); err != nil {
		return err
	}
	return os.Remove(src)
}

type dirCache struct {
	mu      sync.Mutex
	created map[string]struct{}
}

func (dc *dirCache) ensure(path string) error {
	dc.mu.Lock()
	defer dc.mu.Unlock()
	if _, ok := dc.created[path]; ok {
		return nil
	}
	if err := os.MkdirAll(path, 0o755); err != nil {
		return err
	}
	dc.created[path] = struct{}{}
	return nil
}

type stringSlice []string

func (s *stringSlice) String() string { return fmt.Sprintf("%v", *s) }
func (s *stringSlice) Set(val string) error {
	*s = append(*s, val)
	return nil
}

type progress struct {
	totalFiles int64
	totalBytes int64
	moved      atomic.Int64
	movedBytes atomic.Int64
	skipped    atomic.Int64
}

func (p *progress) report(elapsed time.Duration) {
	moved := p.moved.Load()
	movedBytes := p.movedBytes.Load()
	skipped := p.skipped.Load()
	total := p.totalFiles
	pct := float64(0)
	if total > 0 {
		pct = float64(moved) * 100 / float64(total)
	}

	secs := elapsed.Seconds()
	filesPerSec := float64(0)
	mbPerSec := float64(0)
	if secs > 0 {
		filesPerSec = float64(moved) / secs
		mbPerSec = float64(movedBytes) / (1024 * 1024) / secs
	}

	eta := "—"
	remaining := total - moved - skipped
	if filesPerSec > 0 && remaining > 0 {
		etaDur := time.Duration(float64(remaining)/filesPerSec) * time.Second
		eta = etaDur.Truncate(time.Second).String()
	}

	fmt.Fprintf(os.Stderr,
		"\r\033[2K[%s] %d/%d (%.1f%%) | %s/%s | skipped %d | %.0f files/s %.1f MB/s | ETA %s",
		elapsed.Truncate(time.Second),
		moved, total, pct,
		humanBytes(movedBytes), humanBytes(p.totalBytes),
		skipped,
		filesPerSec, mbPerSec,
		eta,
	)
}

func (p *progress) final(elapsed time.Duration) {
	p.report(elapsed)
	fmt.Fprintln(os.Stderr)
}

func humanBytes(b int64) string {
	switch {
	case b >= 1<<30:
		return fmt.Sprintf("%.1f GB", float64(b)/(1<<30))
	case b >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(b)/(1<<20))
	case b >= 1<<10:
		return fmt.Sprintf("%.1f KB", float64(b)/(1<<10))
	default:
		return fmt.Sprintf("%d B", b)
	}
}

func usage() {
	fmt.Fprintf(os.Stderr, `fmover - organize files into year/month/day directories by creation time

usage: fmover [-r] [-c] [-keepdir] [-ctime] [-conflict mode] [-w N] [-p interval] -d <dest> -s <source> [-s <source> ...]

options:
`)
	flag.PrintDefaults()
}

func collectFiles(srcDir string, recursive bool) ([]string, error) {
	var files []string
	if recursive {
		err := filepath.WalkDir(srcDir, func(path string, d os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if !d.IsDir() {
				files = append(files, path)
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	} else {
		entries, err := os.ReadDir(srcDir)
		if err != nil {
			return nil, err
		}
		for _, e := range entries {
			if !e.IsDir() {
				files = append(files, filepath.Join(srcDir, e.Name()))
			}
		}
	}
	return files, nil
}

func main() {
	var srcDirs stringSlice
	flag.Usage = usage
	flag.Var(&srcDirs, "s", "source directory (repeatable)")
	dst := flag.String("d", "", "destination directory (required)")
	workers := flag.Int("w", 4, "number of workers")
	recursive := flag.Bool("r", false, "recurse into subdirectories")
	copyOnly := flag.Bool("c", false, "copy files instead of moving")
	keepDir := flag.Bool("keepdir", false, "keep source directories after move")
	conflict := flag.String("conflict", "overwrite", "conflict resolution: overwrite, skip, rename")
	useCtime := flag.Bool("ctime", false, "use creation time instead of modification time")
	progressInterval := flag.String("p", "", "progress report interval (e.g. 1s, 500ms)")
	flag.Parse()

	if len(srcDirs) == 0 || *dst == "" {
		usage()
		os.Exit(1)
	}

	switch *conflict {
	case conflictOverwrite, conflictSkip, conflictRename:
	default:
		log.Fatalf("invalid -conflict value: %q (must be overwrite, skip, or rename)", *conflict)
	}

	var files []string
	for _, src := range srcDirs {
		found, err := collectFiles(src, *recursive)
		if err != nil {
			log.Fatalf("read source dir %s: %v", src, err)
		}
		files = append(files, found...)
	}

	if len(files) == 0 {
		fmt.Println("no files to move")
		return
	}

	// pre-compute total bytes
	var totalBytes int64
	fileSizes := make(map[string]int64, len(files))
	for _, f := range files {
		info, err := os.Stat(f)
		if err != nil {
			continue
		}
		fileSizes[f] = info.Size()
		totalBytes += info.Size()
	}

	prog := &progress{
		totalFiles: int64(len(files)),
		totalBytes: totalBytes,
	}

	// start progress ticker if requested
	var ticker *time.Ticker
	var stopProgress chan struct{}
	if *progressInterval != "" {
		dur, err := time.ParseDuration(*progressInterval)
		if err != nil {
			log.Fatalf("invalid progress interval: %v", err)
		}
		ticker = time.NewTicker(dur)
		stopProgress = make(chan struct{})
		start := time.Now()
		go func() {
			for {
				select {
				case <-ticker.C:
					prog.report(time.Since(start))
				case <-stopProgress:
					return
				}
			}
		}()
	}

	start := time.Now()

	dc := &dirCache{created: make(map[string]struct{})}
	ch := make(chan string, len(files))
	var wg sync.WaitGroup

	for i := 0; i < *workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for path := range ch {
				var fileTime time.Time
				var err error
				if *useCtime {
					fileTime, err = getCreationTime(path)
				} else {
					fileTime, err = getModTime(path)
				}
				if err != nil {
					log.Printf("skip %s: %v", path, err)
					prog.skipped.Add(1)
					continue
				}

				dir := filepath.Join(*dst,
					fmt.Sprintf("%04d", fileTime.Year()),
					fmt.Sprintf("%02d", fileTime.Month()),
					fmt.Sprintf("%02d", fileTime.Day()),
				)

				if err := dc.ensure(dir); err != nil {
					log.Printf("mkdir %s: %v", dir, err)
					prog.skipped.Add(1)
					continue
				}

				dest, ok := resolveDest(filepath.Join(dir, filepath.Base(path)), *conflict)
				if !ok {
					prog.skipped.Add(1)
					continue
				}
				var opErr error
				if *copyOnly {
					opErr = copyFile(path, dest)
				} else {
					opErr = moveFile(path, dest)
				}
				if opErr != nil {
					log.Printf("%s -> %s: %v", path, dest, opErr)
					prog.skipped.Add(1)
					continue
				}

				prog.moved.Add(1)
				prog.movedBytes.Add(fileSizes[path])
			}
		}()
	}

	for _, f := range files {
		ch <- f
	}
	close(ch)
	wg.Wait()

	if ticker != nil {
		ticker.Stop()
		close(stopProgress)
		prog.final(time.Since(start))
	}

	// remove source directories after move (not copy)
	if !*copyOnly && !*keepDir {
		for _, src := range srcDirs {
			if err := os.RemoveAll(src); err != nil {
				log.Printf("remove source dir %s: %v", src, err)
			}
		}
	}
}

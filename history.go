package main

import (
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"sync"
	"time"
)

const historyLimit = 100

type job struct {
	ID     string
	Source string
	Time   time.Time
	Size   int64
}

type history struct {
	mu   sync.RWMutex
	dir  string
	jobs []job // newest first
}

var receiptFile = regexp.MustCompile(`^([0-9]{19})-(TCP|Bluetooth|USB|Test)\.bin$`)

func openHistory(dir string) (*history, error) {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	files, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	h := &history{dir: dir}
	for i := len(files) - 1; i >= 0 && len(h.jobs) < historyLimit; i-- {
		f := files[i]
		m := receiptFile.FindStringSubmatch(f.Name())
		if m == nil || !f.Type().IsRegular() {
			continue
		}
		info, err := f.Info()
		if err != nil {
			return nil, err
		}
		if info.Size() > maxJob {
			continue
		}
		ns, err := strconv.ParseInt(m[1], 10, 64)
		if err != nil {
			continue
		}
		h.jobs = append(h.jobs, job{m[1], m[2], time.Unix(0, ns), info.Size()})
	}
	return h, nil
}
func (h *history) path(j job) string { return filepath.Join(h.dir, j.ID+"-"+j.Source+".bin") }
func (h *history) save(source string, data []byte) {
	h.mu.Lock()
	defer h.mu.Unlock()
	t := time.Now()
	if len(h.jobs) > 0 && !t.After(h.jobs[0].Time) {
		t = h.jobs[0].Time.Add(time.Nanosecond)
	}
	j := job{strconv.FormatInt(t.UnixNano(), 10), source, t, int64(len(data))}
	path := h.path(j)
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		log.Print(err)
		return
	}
	_, err = f.Write(data)
	cerr := f.Close()
	if err != nil || cerr != nil {
		os.Remove(path)
		log.Printf("saving receipt: %v, close: %v", err, cerr)
		return
	}
	if len(h.jobs) == historyLimit {
		if err := os.Remove(h.path(h.jobs[historyLimit-1])); err != nil {
			log.Print(err)
		}
		h.jobs = h.jobs[:historyLimit-1]
	}
	h.jobs = slices.Insert(h.jobs, 0, j)
	log.Printf("%s: %d bytes → %s", source, len(data), path)
}
func (h *history) list() []job { h.mu.RLock(); defer h.mu.RUnlock(); return slices.Clone(h.jobs) }
func (h *history) read(id string) ([]byte, error) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	for _, j := range h.jobs {
		if j.ID == id {
			return os.ReadFile(h.path(j))
		}
	}
	return nil, fmt.Errorf("receipt not found: %s", id)
}

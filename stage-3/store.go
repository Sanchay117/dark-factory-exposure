package main

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// store is the durable side of the service: an atomic snapshot plus a write-ahead log whose
// records are framed (length, crc32, payload) and group-committed with one fsync per batch.
// Every state-changing request appends its record under the server's write lock, so log order
// is application order, and the response is only written once the record is on disk.
type store struct {
	dir string

	fmu sync.Mutex // serialises file writes and rotation

	mu       sync.Mutex
	cond     *sync.Cond
	f        *os.File
	gen      uint64
	buf      []byte
	appended uint64
	durable  uint64
	failed   error
	records  int // records in the current log file
	wake     chan struct{}
}

type snapshotFile struct {
	Gen   uint64          `json:"gen"`
	State json.RawMessage `json:"state"`
}

const (
	snapshotName = "snapshot.json"
	frameHeader  = 8
	maxFrame     = 1 << 30
)

func walName(gen uint64) string { return fmt.Sprintf("wal-%d.log", gen) }

// openStore reads the snapshot (if any) and the records logged after it. A torn or corrupt
// tail of the log is cut off. The store is not writable until start is called.
func openStore(dir string) (*store, json.RawMessage, [][]byte, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, nil, nil, err
	}
	st := &store{dir: dir, wake: make(chan struct{}, 1)}
	st.cond = sync.NewCond(&st.mu)

	var state json.RawMessage
	if b, err := os.ReadFile(filepath.Join(dir, snapshotName)); err == nil {
		var sf snapshotFile
		if err := json.Unmarshal(b, &sf); err != nil {
			return nil, nil, nil, fmt.Errorf("snapshot unreadable: %w", err)
		}
		st.gen, state = sf.Gen, sf.State
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, nil, nil, err
	}

	path := filepath.Join(dir, walName(st.gen))
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		return nil, nil, nil, err
	}
	recs, valid, err := readFrames(f)
	if err != nil {
		f.Close()
		return nil, nil, nil, err
	}
	if size, _ := f.Seek(0, io.SeekEnd); size != valid {
		if err := f.Truncate(valid); err != nil {
			f.Close()
			return nil, nil, nil, err
		}
	}
	if _, err := f.Seek(valid, io.SeekStart); err != nil {
		f.Close()
		return nil, nil, nil, err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return nil, nil, nil, err
	}
	_ = syncDir(dir)
	st.f = f
	st.records = len(recs)
	st.sweep()
	return st, state, recs, nil
}

// readFrames returns the payloads of the valid prefix of the log and that prefix's length.
func readFrames(f *os.File) ([][]byte, int64, error) {
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return nil, 0, err
	}
	data, err := io.ReadAll(f)
	if err != nil {
		return nil, 0, err
	}
	var recs [][]byte
	pos := 0
	for pos+frameHeader <= len(data) {
		n := int(binary.LittleEndian.Uint32(data[pos:]))
		sum := binary.LittleEndian.Uint32(data[pos+4:])
		if n < 0 || n > maxFrame || pos+frameHeader+n > len(data) {
			break
		}
		payload := data[pos+frameHeader : pos+frameHeader+n]
		if crc32.ChecksumIEEE(payload) != sum {
			break
		}
		recs = append(recs, append([]byte(nil), payload...))
		pos += frameHeader + n
	}
	return recs, int64(pos), nil
}

// sweep removes logs and temporary files that no longer belong to the current generation.
func (st *store) sweep() {
	entries, err := os.ReadDir(st.dir)
	if err != nil {
		return
	}
	keep := walName(st.gen)
	for _, e := range entries {
		name := e.Name()
		if (strings.HasPrefix(name, "wal-") && name != keep) || strings.HasSuffix(name, ".tmp") {
			_ = os.Remove(filepath.Join(st.dir, name))
		}
	}
}

func (st *store) start() { go st.flusher() }

func (st *store) flusher() {
	for range st.wake {
		st.fmu.Lock()
		st.mu.Lock()
		b, n := st.buf, st.appended
		st.buf = nil
		st.mu.Unlock()
		var err error
		if len(b) > 0 {
			if _, err = st.f.Write(b); err == nil {
				err = st.f.Sync()
			}
		}
		st.mu.Lock()
		if err != nil {
			st.failed = err
		} else if n > st.durable {
			st.durable = n
		}
		st.cond.Broadcast()
		st.mu.Unlock()
		st.fmu.Unlock()
	}
}

// append queues a record; the caller holds the server's write lock so the order is the state's.
func (st *store) append(payload []byte) uint64 {
	frame := make([]byte, frameHeader+len(payload))
	binary.LittleEndian.PutUint32(frame, uint32(len(payload)))
	binary.LittleEndian.PutUint32(frame[4:], crc32.ChecksumIEEE(payload))
	copy(frame[frameHeader:], payload)
	st.mu.Lock()
	st.buf = append(st.buf, frame...)
	st.appended++
	st.records++
	seq := st.appended
	st.mu.Unlock()
	select {
	case st.wake <- struct{}{}:
	default:
	}
	return seq
}

// position is the sequence number of the newest queued record.
func (st *store) position() uint64 {
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.appended
}

// wait blocks until every record up to seq is on disk.
func (st *store) wait(seq uint64) error {
	st.mu.Lock()
	defer st.mu.Unlock()
	for st.durable < seq && st.failed == nil {
		st.cond.Wait()
	}
	if st.durable >= seq {
		return nil
	}
	return st.failed
}

// rotate atomically replaces the durable state with snap and an empty log: it flushes what is
// queued, starts the next generation's log, then publishes the snapshot (temp, fsync, rename,
// fsync of the directory) and drops the old log. The caller holds the server's write lock.
func (st *store) rotate(snap []byte) error {
	st.fmu.Lock()
	defer st.fmu.Unlock()

	st.mu.Lock()
	b, n := st.buf, st.appended
	st.buf = nil
	st.mu.Unlock()
	if len(b) > 0 {
		if _, err := st.f.Write(b); err != nil {
			return err
		}
		if err := st.f.Sync(); err != nil {
			return err
		}
	}

	next := st.gen + 1
	nf, err := os.OpenFile(filepath.Join(st.dir, walName(next)), os.O_RDWR|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	if err := nf.Sync(); err != nil {
		nf.Close()
		return err
	}
	if err := syncDir(st.dir); err != nil {
		nf.Close()
		return err
	}
	var doc bytes.Buffer
	_ = json.NewEncoder(&doc).Encode(snapshotFile{Gen: next, State: snap})
	if err := writeAtomic(filepath.Join(st.dir, snapshotName), doc.Bytes()); err != nil {
		nf.Close()
		_ = os.Remove(filepath.Join(st.dir, walName(next)))
		return err
	}

	old, oldGen := st.f, st.gen
	st.mu.Lock()
	st.f, st.gen, st.records = nf, next, 0
	if n > st.durable {
		st.durable = n
	}
	st.cond.Broadcast()
	st.mu.Unlock()
	old.Close()
	_ = os.Remove(filepath.Join(st.dir, walName(oldGen)))
	_ = syncDir(st.dir)
	return nil
}

func writeAtomic(path string, data []byte) error {
	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	return syncDir(filepath.Dir(path))
}

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

//go:build linux

package main

import (
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"time"

	"github.com/google/uuid"
	"golang.org/x/sys/unix"

	"github.com/medik8s/storage-based-remediation/v5/internal/blockdevice"
	"github.com/medik8s/storage-based-remediation/v5/internal/sbdprotocol"
)

const control = "/control"
const device = "/dev/sbr-probe"

type status struct {
	BootID            uuid.UUID `json:"bootID"`
	Incarnation       uuid.UUID `json:"incarnation"`
	PID               int       `json:"pid"`
	State             string    `json:"state"`
	Sequence          uint64    `json:"sequence"`
	CompletedSequence uint64    `json:"completedSequence"`
	Updated           string    `json:"updated"`
	Error             string    `json:"error,omitempty"`
}

func main() {
	if len(os.Args) != 2 {
		log.Fatal("use serve, status, start, pause, or resume")
	}
	var err error
	switch os.Args[1] {
	case "serve":
		err = serve()
	case "status":
		var data []byte
		data, err = os.ReadFile(filepath.Join(control, "status.json"))
		if err == nil {
			_, err = os.Stdout.Write(data)
		}
	case "start", "pause":
		err = os.WriteFile(filepath.Join(control, os.Args[1]), []byte("1\n"), 0600)
	case "resume":
		err = os.Remove(filepath.Join(control, "pause"))
		if os.IsNotExist(err) {
			err = nil
		}
	default:
		err = fmt.Errorf("unknown command %q", os.Args[1])
	}
	if err != nil {
		log.Fatal(err)
	}
}

func save(s status) error {
	s.Updated = time.Now().UTC().Format(time.RFC3339Nano)
	data, err := json.Marshal(s)
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(control, "status.tmp"), append(data, '\n'), 0600); err != nil {
		return err
	}
	return os.Rename(filepath.Join(control, "status.tmp"), filepath.Join(control, "status.json"))
}

func exists(name string) bool {
	_, err := os.Stat(filepath.Join(control, name))
	return err == nil
}

func serve() error {
	boot, err := uuid.Parse(os.Getenv("SBR_TEST_BOOT_ID"))
	if err != nil || boot == uuid.Nil {
		return fmt.Errorf("SBR_TEST_BOOT_ID must contain the target Node boot UUID")
	}
	s := status{BootID: boot, Incarnation: uuid.New(), PID: os.Getpid(), State: "waiting"}
	if err := save(s); err != nil {
		return err
	}
	for !exists("start") {
		time.Sleep(100 * time.Millisecond)
	}
	fd, err := unix.Open(device, unix.O_RDWR|unix.O_DIRECT|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	f := os.NewFile(uintptr(fd), device)
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeDevice == 0 || info.Mode()&os.ModeCharDevice != 0 {
		return fmt.Errorf("%s must be a block device", device)
	}
	buffer := blockdevice.DirectIOAlloc(sbdprotocol.PerNodeHeartbeatSlotSize)
	if n, err := f.ReadAt(buffer, 0); err != nil || n != len(buffer) {
		return fmt.Errorf("read fresh probe header: bytes=%d error=%v", n, err)
	}
	for _, b := range buffer {
		if b != 0 {
			return fmt.Errorf("probe header contains data, refuse to overwrite %s", device)
		}
	}
	var next time.Time
	for {
		if exists("pause") {
			if s.State != "paused" {
				s.State = "paused"
				if err := save(s); err != nil {
					return err
				}
			}
			time.Sleep(100 * time.Millisecond)
			continue
		}
		if s.State != "running" {
			s.State = "running"
			if err := save(s); err != nil {
				return err
			}
		}
		if time.Now().Before(next) {
			time.Sleep(100 * time.Millisecond)
			continue
		}
		s.Sequence++
		frame := sbdprotocol.PerNodeHeartbeat{
			Producer: sbdprotocol.Producer{BootID: s.BootID, Incarnation: s.Incarnation},
			Timestamp: uint64(time.Now().UnixNano()), Sequence: s.Sequence, CompletedSequence: s.CompletedSequence,
		}
		copy(buffer, sbdprotocol.MarshalPerNodeHeartbeat(frame))
		// The next frame advertises completion only after this frame passes write, flush, and direct read checks.
		if n, err := f.WriteAt(buffer, 0); err != nil || n != len(buffer) {
			return fmt.Errorf("write probe: bytes=%d error=%v", n, err)
		}
		if err := f.Sync(); err != nil {
			return err
		}
		if n, err := f.ReadAt(buffer, 0); err != nil || n != len(buffer) {
			return fmt.Errorf("read probe: bytes=%d error=%v", n, err)
		}
		read, err := sbdprotocol.UnmarshalPerNodeHeartbeat(buffer)
		if err != nil || read != frame {
			return fmt.Errorf("probe read differs from submitted frame: %v", err)
		}
		s.CompletedSequence = s.Sequence
		if err := save(s); err != nil {
			return err
		}
		next = time.Now().Add(2 * time.Second)
	}
}

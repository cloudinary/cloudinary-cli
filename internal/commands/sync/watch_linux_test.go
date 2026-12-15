package synccmd

import (
	"io/fs"
	"path/filepath"
	"syscall"
	"testing"
	"unsafe"
)

// inotifyWrites are the events of a change: a create, delete, modify, attribute change (chmod,
// times, link count), move, close after writing, or the watched folder itself deleted or moved.
// Reads (open, access, close without writing) are left out.
const inotifyWrites = syscall.IN_CREATE | syscall.IN_DELETE | syscall.IN_MODIFY | syscall.IN_ATTRIB |
	syscall.IN_MOVED_FROM | syscall.IN_MOVED_TO | syscall.IN_CLOSE_WRITE | syscall.IN_DELETE_SELF | syscall.IN_MOVE_SELF

// watchTree watches every folder under each of dirs with inotify and returns a function that
// returns, after the watched work, every change the kernel reported there ("<folder>/<name>
// <mask>"), from any code in the process: a file created and removed again, or rewritten with
// the same bytes, is reported as surely as one left changed. A lost event (queue overflow) is
// reported too.
func watchTree(t *testing.T, dirs ...string) func() []string {
	t.Helper()
	fd, err := syscall.InotifyInit1(syscall.IN_NONBLOCK | syscall.IN_CLOEXEC)
	if err != nil {
		t.Fatalf("inotify: %v", err)
	}
	t.Cleanup(func() { _ = syscall.Close(fd) })
	names := map[int32]string{}
	for _, d := range dirs {
		err := filepath.WalkDir(d, func(p string, e fs.DirEntry, err error) error {
			if err != nil || !e.IsDir() {
				return err
			}
			wd, err := syscall.InotifyAddWatch(fd, p, inotifyWrites)
			if err != nil {
				return err
			}
			names[int32(wd)] = p
			return nil
		})
		if err != nil {
			t.Fatalf("watch %s: %v", d, err)
		}
	}
	return func() []string {
		var out []string
		buf := make([]byte, 64*1024)
		for {
			n, err := syscall.Read(fd, buf)
			if err == syscall.EAGAIN || n <= 0 {
				return out
			}
			if err != nil {
				t.Fatalf("inotify read: %v", err)
			}
			for off := 0; off+syscall.SizeofInotifyEvent <= n; {
				ev := (*syscall.InotifyEvent)(unsafe.Pointer(&buf[off]))
				name := ""
				if ev.Len > 0 {
					raw := buf[off+syscall.SizeofInotifyEvent : off+syscall.SizeofInotifyEvent+int(ev.Len)]
					for i, c := range raw {
						if c == 0 {
							raw = raw[:i]
							break
						}
					}
					name = string(raw)
				}
				if ev.Mask&syscall.IN_Q_OVERFLOW != 0 {
					out = append(out, "events lost (queue overflow)")
				} else if ev.Mask&inotifyWrites != 0 {
					out = append(out, filepath.Join(names[ev.Wd], name)+" "+maskName(ev.Mask))
				}
				off += syscall.SizeofInotifyEvent + int(ev.Len)
			}
		}
	}
}

// maskName names the change bits of an inotify mask.
func maskName(m uint32) string {
	s := ""
	for _, b := range []struct {
		bit  uint32
		name string
	}{{syscall.IN_CREATE, "create"}, {syscall.IN_DELETE, "delete"}, {syscall.IN_MODIFY, "modify"},
		{syscall.IN_ATTRIB, "attrib"}, {syscall.IN_MOVED_FROM, "moved-from"}, {syscall.IN_MOVED_TO, "moved-to"},
		{syscall.IN_CLOSE_WRITE, "close-write"}, {syscall.IN_DELETE_SELF, "delete-self"}, {syscall.IN_MOVE_SELF, "move-self"}} {
		if m&b.bit != 0 {
			s += b.name + " "
		}
	}
	return s
}

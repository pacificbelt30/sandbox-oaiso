package remotecontrol

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
)

// Linux sockaddr_un names have a small fixed limit. An open directory
// descriptor also lets long home directories and full profile hashes work.
// Keep it open until the listener has unlinked its socket.
func unixPath(path string) (string, func(), error) {
	if len(path) < 104 {
		return path, func() {}, nil
	}
	dir, err := os.Open(filepath.Dir(path))
	if err != nil {
		return "", nil, err
	}
	return fmt.Sprintf("/proc/self/fd/%d/%s", dir.Fd(), filepath.Base(path)), func() { _ = dir.Close() }, nil
}

func listenPrivate(path string) (*net.UnixListener, func(), error) {
	name, release, err := unixPath(path)
	if err != nil {
		return nil, nil, err
	}
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: name, Net: "unix"})
	if err != nil {
		release()
		return nil, nil, err
	}
	closeSocket := func() {
		_ = ln.Close()
		release()
	}
	if err := os.Chmod(path, 0600); err != nil {
		closeSocket()
		return nil, nil, err
	}
	return ln, closeSocket, nil
}

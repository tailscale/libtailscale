package main

import (
	"syscall"
	"testing"
	"time"

	"github.com/tailscale/libtailscale/tsnetctest"
	"golang.org/x/sys/unix"
)

func TestConn(t *testing.T) {
	tsnetctest.RunTestConn(t)

	// RunTestConn cleans up after itself, so there shouldn't be
	// anything left in the global maps.

	servers.mu.Lock()
	rem := len(servers.m)
	servers.mu.Unlock()

	if rem > 0 {
		t.Fatalf("want no remaining tsnet objects, got %d", rem)
	}

	var remConns, remLns int

	for i := 0; i < 50; i++ {
		conns.mu.Lock()
		remConns = len(conns.m)
		conns.mu.Unlock()

		listeners.mu.Lock()
		remLns = len(listeners.m)
		listeners.mu.Unlock()

		if remConns == 0 && remLns == 0 {
			break
		}

		// We are waiting for cleanup goroutines to finish.
		//
		// libtailscale closes one side of a socketpair and
		// then Go responds to the other side being unreadable
		// by closing the connections and listeners.
		//
		// This is inherently asynchronous.
		// Without ditching the standard close(2) and having our
		// own close functions.
		//
		// So we spin for a while
		time.Sleep(100 * time.Millisecond)
	}

	if remConns > 0 {
		t.Errorf("want no remaining tsnet_conn objects, got %d", remConns)
	}

	if remLns > 0 {
		t.Errorf("want no remaining tsnet_listener objects, got %d", remLns)
	}
}

// TestGetRemoteAddr checks that tailscale_getremoteaddr reports the
// right peer address for every accepted connection while fd numbers
// are being reused across connections (tailscale/tailscale#18310).
func TestGetRemoteAddr(t *testing.T) {
	tsnetctest.RunTestGetRemoteAddr(t)
}

// TestAcceptDelayed checks that an accepted connection still delivers
// its peer's data when tailscale_accept runs some time after the
// connection arrived. On Darwin the data was lost when libtailscale
// closed its copy of the connection fd before tailscale_accept had
// received it (tailscale/tailscale#23421).
func TestAcceptDelayed(t *testing.T) {
	tsnetctest.RunTestAcceptDelayed(t)
}

// TestFunnelNoCertDomains checks that tailscale_enable_funnel_to_localhost_plaintext_http1
// returns an error, rather than panicking, when the node has no cert domains.
func TestFunnelNoCertDomains(t *testing.T) {
	tsnetctest.RunTestFunnelNoCertDomains(t)
}

// TestSocketpairCloexec checks that socketpair returns both ends
// close-on-exec, so that spawned processes cannot inherit the
// listener and connection fds.
func TestSocketpairCloexec(t *testing.T) {
	fds, err := socketpair()
	if err != nil {
		t.Fatal(err)
	}
	defer syscall.Close(fds[0])
	defer syscall.Close(fds[1])

	for _, fd := range fds {
		flags, err := unix.FcntlInt(uintptr(fd), syscall.F_GETFD, 0)
		if err != nil {
			t.Fatal(err)
		}
		if flags&syscall.FD_CLOEXEC == 0 {
			t.Errorf("socketpair end %d is not close-on-exec", fd)
		}
	}
}

// TestRecvFdCloexec exercises the SCM_RIGHTS receive path TsnetAccept
// uses: an fd passed over the listener socketpair must be
// close-on-exec by the time it reaches C (via MSG_CMSG_CLOEXEC in
// recvFlags on Linux, via closeOnExec on platforms without it).
func TestRecvFdCloexec(t *testing.T) {
	sp, err := socketpair()
	if err != nil {
		t.Fatal(err)
	}
	defer syscall.Close(sp[0])
	defer syscall.Close(sp[1])

	// The fd we ship across the socketpair.
	pair, err := socketpair()
	if err != nil {
		t.Fatal(err)
	}
	defer syscall.Close(pair[0])
	defer syscall.Close(pair[1])

	var rec [listenAddrLen]byte
	copy(rec[:], "1.2.3.4")
	if err := syscall.Sendmsg(sp[0], rec[:], syscall.UnixRights(pair[0]), nil, 0); err != nil {
		t.Fatal(err)
	}

	data := make([]byte, listenAddrLen)
	cbuf := make([]byte, syscall.CmsgSpace(4))
	n, oobn, _, _, err := syscall.Recvmsg(sp[1], data, cbuf, recvFlags)
	if err != nil {
		t.Fatal(err)
	}
	if n != listenAddrLen {
		t.Fatalf("got %d bytes, want %d", n, listenAddrLen)
	}
	scms, err := syscall.ParseSocketControlMessage(cbuf[:oobn])
	if err != nil {
		t.Fatal(err)
	}
	if len(scms) != 1 {
		t.Fatalf("got %d control messages, want 1", len(scms))
	}
	fds, err := syscall.ParseUnixRights(&scms[0])
	if err != nil {
		t.Fatal(err)
	}
	if len(fds) != 1 {
		t.Fatalf("got %d fds, want 1", len(fds))
	}
	closeOnExec(fds[0]) // mirrors TsnetAccept
	defer syscall.Close(fds[0])

	flags, err := unix.FcntlInt(uintptr(fds[0]), syscall.F_GETFD, 0)
	if err != nil {
		t.Fatal(err)
	}
	if flags&syscall.FD_CLOEXEC == 0 {
		t.Errorf("fd received via SCM_RIGHTS is not close-on-exec")
	}
}

// cInt converts v to the key type of m. Tests use it to make C.int
// values, because a test file cannot import "C".
func cInt[K ~int32, V any](m map[K]V, v int) K {
	return K(v)
}

// initMap makes *m a non-nil map.
func initMap[K comparable, V any](m *map[K]V) {
	if *m == nil {
		*m = map[K]V{}
	}
}

// fdOpen reports whether fd is an open file descriptor.
func fdOpen(fd int) bool {
	_, err := unix.FcntlInt(uintptr(fd), syscall.F_GETFD, 0)
	return err == nil
}

// TestListenerHoldsSentFds checks that the listener keeps its copy of
// each connection fd open until TsnetAccept has received that
// connection, and that tearing the listener down closes the copies
// that were never received (tailscale/tailscale#23421).
func TestListenerHoldsSentFds(t *testing.T) {
	sp, err := socketpair()
	if err != nil {
		t.Fatal(err)
	}
	defer syscall.Close(sp[0])
	defer syscall.Close(sp[1])

	fdC := cInt(listeners.m, sp[0])
	ln := newListener(&server{}, nil, sp[1])
	listeners.mu.Lock()
	initMap(&listeners.m)
	listeners.m[fdC] = ln
	listeners.mu.Unlock()
	defer func() {
		listeners.mu.Lock()
		delete(listeners.m, fdC)
		listeners.mu.Unlock()
	}()

	// Each connection is a socketpair. sent[i] is the end the listener
	// passes to C, and peers[i] is the other end.
	var sent, peers [3]int
	for i := range sent {
		pair, err := socketpair()
		if err != nil {
			t.Fatal(err)
		}
		sent[i], peers[i] = pair[0], pair[1]
		defer syscall.Close(peers[i])
	}

	var rec [listenAddrLen]byte
	copy(rec[:], "1.2.3.4")
	for i := 0; i < 2; i++ {
		if err := ln.sendConn(sent[i], rec[:]); err != nil {
			t.Fatalf("sendConn %d: %v", i, err)
		}
		if !fdOpen(sent[i]) {
			t.Fatalf("sender fd %d was closed before TsnetAccept received it", i)
		}
	}

	if _, err := syscall.Write(peers[0], []byte("hello")); err != nil {
		t.Fatal(err)
	}
	got := cInt(listeners.m, -1)
	if ret := TsnetAccept(fdC, &got); ret != 0 {
		t.Fatalf("TsnetAccept = %d: %s", ret, ln.s.lastErr)
	}
	defer syscall.Close(int(got))
	if fdOpen(sent[0]) {
		t.Errorf("sender fd 0 is still open after TsnetAccept received it")
	}
	if !fdOpen(sent[1]) {
		t.Errorf("sender fd 1 was closed before TsnetAccept received it")
	}
	buf := make([]byte, 16)
	n, err := syscall.Read(int(got), buf)
	if err != nil || string(buf[:n]) != "hello" {
		t.Errorf("read from accepted conn = %q, %v; want %q", buf[:n], err, "hello")
	}

	ln.closePending()
	if fdOpen(sent[1]) {
		t.Errorf("sender fd 1 is still open after closePending")
	}

	// A closed listener closes the fd it is handed and queues nothing.
	if err := ln.sendConn(sent[2], rec[:]); err != errListenerClosed {
		t.Errorf("sendConn on closed listener = %v, want errListenerClosed", err)
	}
	if fdOpen(sent[2]) {
		t.Errorf("sender fd 2 is still open after sendConn on a closed listener")
	}
}

// TestClosePendingDuringSend checks that closePending does not close
// the fd that sendConn is sending. Sendmsg must not run on an fd
// number that was closed and may have been reused.
func TestClosePendingDuringSend(t *testing.T) {
	var fds [2]int
	for i := range fds {
		pair, err := socketpair()
		if err != nil {
			t.Fatal(err)
		}
		fds[i] = pair[0]
		defer syscall.Close(pair[1])
	}
	defer syscall.Close(fds[1])

	// The state sendConn leaves while its Sendmsg call for fds[1] runs.
	ln := newListener(&server{}, nil, -1)
	ln.pending = []int{fds[0], fds[1]}
	ln.sending = true

	ln.closePending()
	if fdOpen(fds[0]) {
		t.Errorf("fd 0 is still open after closePending")
	}
	if !fdOpen(fds[1]) {
		t.Errorf("closePending closed fd 1 while sendConn was sending it")
	}
}

func TestExtractIP(t *testing.T) {
	ipv4 := "1.23.33.4:12343"
	ipv6 := "[1::2234::34fc::44]:56576"

	got4 := extractIP(ipv4)
	got6 := extractIP(ipv6)

	want4 := "1.23.33.4"
	want6 := "[1::2234::34fc::44]"

	if got4 != want4 {
		t.Errorf("ipv4 port stripping failed")
	}

	if got6 != want6 {
		t.Errorf("ipv6 port stripping failed %s != %s", got6, want6)
	}
}

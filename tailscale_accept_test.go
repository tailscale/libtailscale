// Copyright (c) Tailscale Inc & AUTHORS
// SPDX-License-Identifier: BSD-3-Clause

package main

import (
	"syscall"
	"testing"

	"golang.org/x/sys/unix"
)

// acceptRecvResult is one result of a fake recvmsg call.
type acceptRecvResult struct {
	data []byte
	oob  []byte
	err  error
}

// fakeAcceptRecv returns an acceptRecvmsg that serves results in order.
func fakeAcceptRecv(t *testing.T, results ...acceptRecvResult) acceptRecvmsg {
	t.Helper()
	var i int
	return func(fd int, p, oob []byte, flags int) (int, int, int, syscall.Sockaddr, error) {
		if i >= len(results) {
			t.Fatalf("recvmsg call %d, want at most %d calls", i+1, len(results))
		}
		r := results[i]
		i++
		if r.err != nil {
			// syscall.Recvmsg reports -1 bytes on error.
			return -1, 0, 0, nil, r.err
		}
		if n := copy(p, r.data); n != len(r.data) {
			t.Fatalf("recvmsg call %d: copied %d of %d bytes", i, n, len(r.data))
		}
		oobn := copy(oob, r.oob)
		if oobn != len(r.oob) {
			t.Fatalf("recvmsg call %d: copied %d of %d control bytes", i, oobn, len(r.oob))
		}
		return len(r.data), oobn, 0, nil, nil
	}
}

// TestRecvAcceptRecordSplitRead sends a record in two parts with the
// connection fd attached to the first part. The fd must survive the
// completion read and the address must be assembled from both parts.
// The original loop drops the control message before parsing it.
func TestRecvAcceptRecordSplitRead(t *testing.T) {
	sp, err := socketpair()
	if err != nil {
		t.Fatal(err)
	}
	defer syscall.Close(sp[0])
	defer syscall.Close(sp[1])

	conn, err := socketpair()
	if err != nil {
		t.Fatal(err)
	}
	defer syscall.Close(conn[0])
	defer syscall.Close(conn[1])

	rec := make([]byte, listenAddrLen)
	copy(rec, "100.64.0.1")

	addr, fd, err := recvAcceptRecord(sp[1], fakeAcceptRecv(t,
		acceptRecvResult{data: rec[:10], oob: syscall.UnixRights(conn[0])},
		acceptRecvResult{data: rec[10:]},
	))
	if err != nil {
		t.Fatalf("recvAcceptRecord: %v", err)
	}
	defer syscall.Close(fd)

	if addr != "100.64.0.1" {
		t.Errorf("addr = %q, want %q", addr, "100.64.0.1")
	}
	if fd != conn[0] {
		t.Errorf("fd = %d, want %d", fd, conn[0])
	}
}

// TestRecvAcceptRecordEINTR checks that an interrupted read before any
// bytes were transferred does not move the record offset.
func TestRecvAcceptRecordEINTR(t *testing.T) {
	sp, err := socketpair()
	if err != nil {
		t.Fatal(err)
	}
	defer syscall.Close(sp[0])
	defer syscall.Close(sp[1])

	conn, err := socketpair()
	if err != nil {
		t.Fatal(err)
	}
	defer syscall.Close(conn[0])
	defer syscall.Close(conn[1])

	rec := make([]byte, listenAddrLen)
	copy(rec, "100.64.0.2")

	addr, fd, err := recvAcceptRecord(sp[1], fakeAcceptRecv(t,
		acceptRecvResult{err: syscall.EINTR},
		acceptRecvResult{data: rec, oob: syscall.UnixRights(conn[0])},
	))
	if err != nil {
		t.Fatalf("recvAcceptRecord: %v", err)
	}
	defer syscall.Close(fd)

	if addr != "100.64.0.2" {
		t.Errorf("addr = %q, want %q", addr, "100.64.0.2")
	}
	if fd != conn[0] {
		t.Errorf("fd = %d, want %d", fd, conn[0])
	}
}

// TestRecvAcceptRecordClosesFdsOnError checks that an fd received
// before a record is rejected is closed rather than leaked.
func TestRecvAcceptRecordClosesFdsOnError(t *testing.T) {
	sp, err := socketpair()
	if err != nil {
		t.Fatal(err)
	}
	defer syscall.Close(sp[0])
	defer syscall.Close(sp[1])

	conn, err := socketpair()
	if err != nil {
		t.Fatal(err)
	}

	rec := make([]byte, listenAddrLen)
	copy(rec, "100.64.0.3")

	_, _, err = recvAcceptRecord(sp[1], fakeAcceptRecv(t,
		acceptRecvResult{data: rec[:10], oob: syscall.UnixRights(conn[0])},
		acceptRecvResult{}, // EOF mid-record
	))
	if err == nil {
		t.Fatal("recvAcceptRecord succeeded on a truncated record")
	}

	if _, err := unix.FcntlInt(uintptr(conn[0]), syscall.F_GETFD, 0); err != syscall.EBADF {
		t.Errorf("fd %d was not closed: fcntl error %v", conn[0], err)
	}
}

// ff-egress gives a worker in an isolated network namespace an HTTP proxy.
// Only the proxy can open Internet sockets. The inherited Unix control socket
// goes away with the worker, including when the host kills it during a cutover.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/feral-file/ffos-user/components/feral-controld/contentpath"
)

func socketpair(kind int) ([2]int, error) {
	return syscall.Socketpair(syscall.AF_UNIX, kind|syscall.SOCK_CLOEXEC, 0)
}

// Linux parent-death signals follow the thread that spawned the child.
// Keep launch and exec on the process leader, including across worker exec.

func daemon(mode string, files ...*os.File) error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	child := exec.Command(self, mode)
	if mode == "relay" || mode == "capture-relay" {
		child.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
	}
	// Player control pipes and compositor feedback belong only to the worker.
	// ExtraFiles explicitly remaps the broker channels needed by the helper.
	for fd := uintptr(3); fd <= 6; fd++ {
		flags, _, errno := syscall.Syscall(syscall.SYS_FCNTL, fd, syscall.F_GETFD, 0)
		if errno == 0 && flags&syscall.FD_CLOEXEC == 0 {
			if _, _, err := syscall.Syscall(syscall.SYS_FCNTL, fd, syscall.F_SETFD, flags|syscall.FD_CLOEXEC); err != 0 {
				return err
			}
			defer syscall.Syscall(syscall.SYS_FCNTL, fd, syscall.F_SETFD, flags)
		}
	}
	child.ExtraFiles = files
	child.Stderr = os.Stderr
	return child.Start()
}

// Pass the actual descriptor numbers to the next stage. A fixed dup3 target
// may already belong to the Go runtime's poller or a player control pipe.
func launch(mode string, args []string) error {
	capture := strings.HasPrefix(mode, "capture-")
	if len(args) == 0 {
		return errors.New("missing worker command")
	}
	if mode == "host" || mode == "capture-host" {
		inside := "inside"
		if capture {
			inside = "capture-inside"
		}
		worker := slices.Index(args, inside)
		if worker < 1 {
			return errors.New("missing isolated worker")
		}
		pair, err := socketpair(syscall.SOCK_SEQPACKET)
		if err != nil {
			return err
		}
		if err = daemon("serve", os.NewFile(uintptr(pair[0]), "broker")); err != nil {
			return err
		}
		descriptors := []int{pair[1]}
		if capture {
			port, err := strconv.Atoi(args[0])
			if err != nil || port < 1024 || port > 65535 || port == 17873 {
				return errors.New("invalid capture port")
			}
			args = args[1:]
			worker--
			listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: port})
			if err != nil {
				return err
			}
			debug, err := listener.File()
			listener.Close()
			if err != nil {
				return err
			}
			defer debug.Close()
			descriptors = append(descriptors, int(debug.Fd()))
		}
		for i, fd := range descriptors {
			if _, _, errno := syscall.Syscall(syscall.SYS_FCNTL, uintptr(fd), syscall.F_SETFD, 0); errno != 0 {
				return errno
			}
			args = slices.Insert(args, worker+1+i, strconv.Itoa(fd))
		}
	} else {
		role := "relay"
		if capture {
			role = "capture-relay"
		}
		var files []*os.File
		for _, kind := range []int{syscall.SOCK_SEQPACKET, syscall.SOCK_STREAM} {
			if len(args) < 2 {
				return errors.New("missing worker channel")
			}
			fd, err := strconv.Atoi(args[0])
			if err != nil || fd < 3 {
				return errors.New("invalid worker channel")
			}
			if actual, err := syscall.GetsockoptInt(fd, syscall.SOL_SOCKET, syscall.SO_TYPE); err != nil || actual != kind {
				return errors.New("missing artwork broker or capture listener")
			}
			files = append(files, os.NewFile(uintptr(fd), "channel"))
			args = args[1:]
			if !capture {
				break
			}
		}
		l, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 17873})
		if err != nil {
			return err
		}
		f, err := l.File()
		if err != nil {
			return err
		}
		files = slices.Insert(files, 1, f)
		err = daemon(role, files...)
		for _, file := range files {
			file.Close()
		}
		if err != nil {
			return err
		}
	}
	return syscall.Exec(args[0], args, os.Environ())
}

func dial(ctx context.Context, network, address string) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	n, err := strconv.Atoi(port)
	if err != nil || n < 1 || n > 65535 {
		return nil, errors.New("invalid port")
	}
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	var ips []netip.Addr
	if ip, err := netip.ParseAddr(host); err == nil {
		ips = []netip.Addr{ip}
	} else {
		if !contentpath.PublicName(host) {
			return nil, errors.New("local name")
		}
		ips, err = (&net.Resolver{PreferGo: true}).LookupNetIP(ctx, "ip", host+".")
		if err != nil {
			return nil, err
		}
	}
	for _, ip := range ips {
		if !contentpath.PublicIP(ip) {
			return nil, errors.New("non-public address")
		}
	}
	for _, ip := range ips {
		if !contentpath.PublicRoute(ctx, ip) {
			continue
		}
		d := net.Dialer{Timeout: 8 * time.Second}
		if c, err := d.DialContext(ctx, network, net.JoinHostPort(ip.Unmap().String(), port)); err == nil {
			return c, nil
		}
	}
	return nil, errors.New("no permitted route")
}

func bridge(a, b net.Conn) {
	defer a.Close()
	defer b.Close()
	// A worker disconnect must retire both directions of a CONNECT tunnel,
	// even when the remote server keeps its response open.
	go func() { io.Copy(b, a); b.Close() }()
	io.Copy(a, b)
}

var transport = &http.Transport{DialContext: dial, DisableCompression: true, DisableKeepAlives: true, ResponseHeaderTimeout: 30 * time.Second}

func proxy(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodConnect {
		ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
		defer cancel()
		dst, err := dial(ctx, "tcp", r.Host)
		if err != nil {
			proxyFailure(w, r, err)
			return
		}
		c, buf, err := w.(http.Hijacker).Hijack()
		if err != nil {
			dst.Close()
			return
		}
		if _, err = c.Write([]byte("HTTP/1.1 200 Connection Established\r\n\r\n")); err != nil {
			c.Close()
			dst.Close()
			return
		}
		if n := buf.Reader.Buffered(); n > 0 {
			io.CopyN(dst, buf.Reader, int64(n))
		}
		bridge(c, dst)
		return
	}
	if r.URL.Scheme != "http" || r.URL.Host == "" {
		http.Error(w, "Expected HTTP proxy request", 400)
		return
	}
	proxyHTTP(w, r)
}

// Each worker and media fill keeps its private control channel. Give it
// only connected streams to the system broker, never an Internet socket.
func streams(fd int) error {
	for {
		var request [1]byte
		n, err := syscall.Read(fd, request[:])
		if err == syscall.EINTR {
			continue
		}
		if err != nil {
			return err
		}
		if n != 1 {
			return io.EOF
		}
		c, err := net.DialTimeout("unix", contentpath.BrokerSocket, 2*time.Second)
		if err != nil {
			return errors.New("artwork broker unavailable")
		}
		f, err := c.(*net.UnixConn).File()
		c.Close()
		if err != nil {
			return err
		}
		err = syscall.Sendmsg(fd, request[:], syscall.UnixRights(int(f.Fd())), nil, 0)
		f.Close()
		if err != nil {
			return err
		}
	}
}

func broker() error {
	inherited := os.NewFile(3, "artwork.socket")
	l, err := net.FileListener(inherited)
	inherited.Close()
	if err != nil {
		return err
	}
	if l.Addr().Network() != "unix" || l.Addr().String() != contentpath.BrokerSocket {
		return errors.New("unexpected broker listener")
	}
	server := http.Server{Handler: http.HandlerFunc(proxy), ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 65536}
	return server.Serve(l)
}

func relay() error {
	l, err := net.FileListener(os.NewFile(4, "listener"))
	if err != nil {
		return err
	}
	slots := make(chan struct{}, 64)
	for {
		slots <- struct{}{}
		c, err := l.Accept()
		if err != nil {
			return err
		}
		if _, err = syscall.Write(3, []byte{1}); err != nil {
			return err
		}
		ancillary := make([]byte, syscall.CmsgSpace(4))
		_, n, _, _, err := syscall.Recvmsg(3, make([]byte, 1), ancillary, syscall.MSG_CMSG_CLOEXEC)
		if err != nil {
			return err
		}
		msgs, err := syscall.ParseSocketControlMessage(ancillary[:n])
		if err != nil || len(msgs) != 1 {
			return errors.New("broker disconnected")
		}
		fds, err := syscall.ParseUnixRights(&msgs[0])
		if err != nil || len(fds) != 1 {
			return errors.New("invalid broker response")
		}
		f := os.NewFile(uintptr(fds[0]), "stream")
		dst, err := net.FileConn(f)
		f.Close()
		if err != nil {
			return err
		}
		go func() { defer func() { <-slots }(); bridge(c, dst) }()
	}
}

func run(args []string) {
	if len(args) < 2 {
		log.Fatal("missing mode")
	}
	var err error
	switch args[1] {
	case "host", "capture-host", "capture-inside", "inside":
		err = launch(args[1], args[2:])
	case "serve":
		err = streams(3)
	case "broker":
		err = broker()
	case "capture-relay":
		go forwardDebug()
		err = relay()
	case "relay":
		err = relay()
	default:
		err = fmt.Errorf("unknown mode")
	}
	if err != nil && !errors.Is(err, io.EOF) {
		log.Fatal(err)
	}
}

// The relay accepts host CDP clients and connects to the same loopback
// port inside its namespace. Neither listener nor control FD reaches CEF.
func forwardDebug() {
	l, err := net.FileListener(os.NewFile(5, "debug"))
	if err != nil {
		log.Fatal("capture listener unavailable")
	}
	for {
		c, err := l.Accept()
		if err != nil {
			log.Fatal("capture listener stopped")
		}
		go func() {
			dst, err := net.DialTimeout("tcp4", l.Addr().String(), time.Second)
			if err != nil {
				c.Close()
				return
			}
			bridge(c, dst)
		}()
	}
}

package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"
)

type network struct {
	iface *net.Interface
	lan   netip.Prefix // includes the host bits of the bridge address
	port  int
}

func (n network) address() string {
	return net.JoinHostPort(n.lan.Addr().String(), strconv.Itoa(n.port))
}
func (n network) hostname() string { return fmt.Sprintf("inklink-%x.local", n.lan.Addr().As4()) }
func (n network) local(ip netip.Addr) bool {
	return n.lan.Contains(ip) && !ip.IsUnspecified() && !ip.IsMulticast()
}

func selectNetwork(name string, port int) (network, error) {
	if port < 1 || port > 65535 {
		return network{}, errors.New("invalid port")
	}
	ifaces, err := net.Interfaces()
	if err != nil {
		return network{}, err
	}
	var selected network
	for _, i := range ifaces {
		if i.Flags&net.FlagUp == 0 || (name != "" && name != i.Name) {
			continue
		}
		addrs, err := i.Addrs()
		if err != nil {
			return network{}, err
		}
		for _, a := range addrs {
			prefix, err := netip.ParsePrefix(a.String())
			if err != nil || !prefix.Addr().Is4() {
				continue
			}
			if !prefix.Addr().IsPrivate() && !(name != "" && prefix.Addr().IsLoopback()) {
				continue
			}
			if selected.iface != nil {
				return network{}, errors.New("multiple private networks: select your LAN with -iface")
			}
			selected = network{&i, prefix, port}
			break
		}
	}
	if selected.iface == nil {
		return network{}, errors.New("no private IPv4 LAN found; set -iface to your LAN interface")
	}
	return selected, nil
}

// Only accept literal addresses. Discovered and web-added printers must be on
// the LAN; an operator may explicitly configure another private subnet or local CUPS.
func (n network) endpoint(raw string, operator bool) (string, error) {
	raw = strings.TrimSpace(raw)
	if !strings.Contains(raw, "://") {
		raw = "ipp://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "ipp" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || len(raw) > 512 {
		return "", errors.New("enter an IPv4 address or ipp://address:port/path")
	}
	ip, err := netip.ParseAddr(u.Hostname())
	if err != nil || !ip.Is4() || !(ip.IsPrivate() || ip.IsLoopback()) || (!operator && (!n.local(ip) || ip == n.lan.Addr())) {
		return "", errors.New("use a printer IPv4 address on the LAN")
	}
	port := 631
	if u.Port() != "" {
		port, err = strconv.Atoi(u.Port())
	}
	if err != nil || port < 1 || port > 65535 || (ip == n.lan.Addr() && port == n.port) {
		return "", errors.New("invalid printer port or loop to bridge")
	}
	if port == 9100 || port == 515 {
		return "", errors.New("use an IPP queue, not a raw JetDirect or LPD port")
	}
	if u.Path == "" {
		u.Path = "/ipp/print"
	}
	u.Host = net.JoinHostPort(ip.String(), strconv.Itoa(port))
	return u.String(), nil
}

func run() error {
	iface := flag.String("iface", "", "LAN network interface (required if more than one private network)")
	port := flag.Int("port", 8631, "TCP port for AirPrint and dashboard")
	auto := flag.Bool("auto", true, "automatically share compatible discovered printers")
	admin := flag.String("admin", "", "restrict dashboard and API access to this LAN IPv4 address")
	state := flag.String("state", "", "optional JSON file for manual printers and sharing preferences")
	var printers []string
	flag.Func("printer", "fixed IPP printer address (repeatable)", func(v string) error { printers = append(printers, v); return nil })
	flag.Parse()
	n, err := selectNetwork(*iface, *port)
	if err != nil {
		return err
	}
	b, err := newBridge(n, *auto, *state, printers)
	if err != nil {
		return err
	}
	if *admin != "" {
		b.admin, err = netip.ParseAddr(*admin)
		if err != nil || !n.local(b.admin) {
			return errors.New("-admin must be an IPv4 address on the selected LAN")
		}
	}
	listener, err := net.Listen("tcp4", n.address())
	if err != nil {
		return err
	}
	defer listener.Close()
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	var md *bonjour
	if !n.lan.Addr().IsLoopback() {
		md, err = listenBonjour(n)
		if err != nil {
			return fmt.Errorf("mDNS: %w", err)
		}
		defer md.close()
		go md.run(ctx, b)
	}
	go b.monitor(ctx)
	server := &http.Server{Handler: b.handler(), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Minute, WriteTimeout: 11 * time.Minute, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 16 << 10}
	log.Printf("Inklink on %s — http://%s/", n.iface.Name, n.address())
	stopped := make(chan error, 1)
	go func() { stopped <- server.Serve(listener) }()
	select {
	case err := <-stopped:
		return err
	case <-ctx.Done():
		if md != nil {
			<-md.done
		}
		deadline, stop := context.WithTimeout(context.Background(), 10*time.Second)
		defer stop()
		return server.Shutdown(deadline)
	}
}

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

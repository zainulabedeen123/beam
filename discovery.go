package main

import (
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Discovery works in several layers so devices find each other on any network:
//  1. UDP broadcast and multicast beacons every 2 s on every network interface
//     (instant, zero config; some routers pass only one of the two).
//  2. Direct HTTP "hello" probes to the last known address of every paired device
//     (works when a router filters broadcasts, e.g. some mesh Wi-Fi systems).
//  3. A sweep of the local subnet while a paired device is missing, and right
//     away whenever this computer's network changes (finds a new IP address).
//  4. Tailscale (tailscale.go): hellos to every online Tailscale peer, for
//     networks that block devices from reaching each other.

var mcastGroup = net.IPv4(239, 255, 77, 80)

// mcastPort is the multicast port paired with a beacon (discovery) port.
func mcastPort(disc int) int { return disc + 1 }

func localNets() []*net.IPNet {
	var out []*net.IPNet
	ifs, err := net.Interfaces()
	if err != nil {
		return nil
	}
	for _, ifc := range ifs {
		if ifc.Flags&net.FlagUp == 0 || ifc.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, err := ifc.Addrs()
		if err != nil {
			continue
		}
		for _, ad := range addrs {
			n, ok := ad.(*net.IPNet)
			if !ok {
				continue
			}
			ip4 := n.IP.To4()
			if ip4 == nil || tsCGNAT.Contains(ip4) { // Tailscale is handled separately
				continue
			}
			ones, bits := n.Mask.Size()
			if bits == 128 {
				ones -= 96
			}
			if ones <= 0 || ones >= 31 {
				continue
			}
			out = append(out, &net.IPNet{IP: ip4, Mask: net.CIDRMask(ones, 32)})
		}
	}
	return out
}

func primaryIP() string {
	c, err := net.Dial("udp4", "192.0.2.1:9") // no packet is sent; just asks the routing table
	if err != nil {
		return ""
	}
	defer c.Close()
	return c.LocalAddr().(*net.UDPAddr).IP.String()
}

// localIPs lists this machine's LAN addresses, the default-route one first.
func localIPs() []string {
	var out []string
	seen := map[string]bool{}
	if p := primaryIP(); p != "" && !strings.HasPrefix(p, "127.") {
		out = append(out, p)
		seen[p] = true
	}
	var linkLocal []string
	for _, n := range localNets() {
		s := n.IP.String()
		if seen[s] {
			continue
		}
		seen[s] = true
		if strings.HasPrefix(s, "169.254.") {
			linkLocal = append(linkLocal, s)
		} else {
			out = append(out, s)
		}
	}
	return append(out, linkLocal...)
}

func broadcastAddrs() []net.IP {
	seen := map[string]bool{}
	var out []net.IP
	add := func(ip net.IP) {
		if s := ip.String(); !seen[s] {
			seen[s] = true
			out = append(out, ip)
		}
	}
	if os.Getenv("BEAM_BEACON_TO") != "" { // test mode: several agents on one machine
		add(net.IPv4(127, 0, 0, 1).To4())
	}
	for _, n := range localNets() {
		b := make(net.IP, 4)
		for i := 0; i < 4; i++ {
			b[i] = n.IP[i] | ^n.Mask[i]
		}
		add(b)
	}
	add(net.IPv4bcast.To4())
	return out
}

func beaconPorts() []int {
	ports := []int{discPort}
	for _, s := range strings.Split(os.Getenv("BEAM_BEACON_TO"), ",") {
		if p, err := strconv.Atoi(strings.TrimSpace(s)); err == nil && p != discPort {
			ports = append(ports, p)
		}
	}
	return ports
}

func (a *Agent) discovery() {
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.ParseIP(bindAddr), Port: discPort})
	if err != nil {
		log.Printf("discovery: can't listen on UDP %d (%v); relying on direct probes", discPort, err)
		conn, err = net.ListenUDP("udp4", &net.UDPAddr{})
		if err != nil {
			log.Printf("discovery disabled: %v", err)
			return
		}
	}
	go a.discRead(conn)
	var mc *net.UDPConn
	if os.Getenv("BEAM_BEACON_TO") == "" { // multicast isn't used in single-machine tests
		if mc, err = net.ListenMulticastUDP("udp4", nil, &net.UDPAddr{IP: mcastGroup, Port: mcastPort(discPort)}); err == nil {
			go a.discRead(mc)
		} else {
			log.Printf("discovery: multicast unavailable (%v)", err)
			mc = nil
		}
	}
	tk := time.NewTicker(2 * time.Second)
	defer tk.Stop()
	for {
		a.beacon(conn)
		select {
		case <-tk.C:
		case <-a.netKick:
		case <-a.quit:
			conn.Close()
			if mc != nil {
				mc.Close()
			}
			return
		}
	}
}

func (a *Agent) beacon(conn *net.UDPConn) {
	b, _ := json.Marshal(a.makeIdent("beacon"))
	for _, ip := range broadcastAddrs() {
		for _, port := range beaconPorts() {
			conn.WriteToUDP(b, &net.UDPAddr{IP: ip, Port: port})
		}
	}
	if os.Getenv("BEAM_BEACON_TO") == "" {
		conn.WriteToUDP(b, &net.UDPAddr{IP: mcastGroup, Port: mcastPort(discPort)})
	}
}

func (a *Agent) isOnline(id string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	p := a.peers[id]
	return p != nil && p.online()
}

func (a *Agent) discRead(conn *net.UDPConn) {
	buf := make([]byte, 4096)
	myID, _, _ := a.me()
	for {
		n, src, err := conn.ReadFromUDP(buf)
		if err != nil {
			select {
			case <-a.quit:
				return
			default:
			}
			if errors.Is(err, net.ErrClosed) {
				return
			}
			// Windows reports ICMP "port unreachable" as a read error; just keep going.
			time.Sleep(50 * time.Millisecond)
			continue
		}
		var in Ident
		if json.Unmarshal(buf[:n], &in) != nil || in.App != "beam" || in.ID == myID {
			continue
		}
		wasOnline := a.isOnline(in.ID)
		ok := a.checkIdent("beacon", in)
		a.observe(in, src.IP.String(), ok)
		if !ok {
			a.maybeRekey("beacon", in, src.IP.String(), in.Port)
		}
		if !wasOnline { // answer straight away so both sides see each other instantly
			b, _ := json.Marshal(a.makeIdent("beacon"))
			conn.WriteToUDP(b, src)
		}
	}
}

func (a *Agent) hello(addr string, port int) (Ident, bool, error) {
	return a.helloWith(a.quick, addr, port)
}

func (a *Agent) helloWith(c *http.Client, addr string, port int) (Ident, bool, error) {
	path := "/api/peer/hello"
	req, err := http.NewRequest("GET", "http://"+net.JoinHostPort(addr, strconv.Itoa(port))+path, nil)
	if err != nil {
		return Ident{}, false, err
	}
	a.signReq(req, path)
	resp, err := c.Do(req)
	if err != nil {
		return Ident{}, false, err
	}
	defer resp.Body.Close()
	var in Ident
	if err := json.NewDecoder(io.LimitReader(resp.Body, 8192)).Decode(&in); err != nil || in.App != "beam" {
		return Ident{}, false, errors.New("not a Beam device")
	}
	paired := a.checkIdent("hello", in)
	a.observe(in, addr, paired)
	if !paired {
		a.maybeRekey("hello", in, addr, port)
	}
	return in, paired, nil
}

func (a *Agent) prober() {
	tk := time.NewTicker(4 * time.Second)
	defer tk.Stop()
	var nextSweep time.Time
	backoff := 30 * time.Second
	first := true
	lastNet := strings.Join(localIPs(), ",")
	for {
		if !first {
			select {
			case <-tk.C:
			case <-a.quit:
				return
			}
		}
		first = false
		// Network changed (other Wi-Fi, new IP, VPN up/down): look again right away.
		if cur := strings.Join(localIPs(), ","); cur != lastNet {
			log.Printf("network changed: %s", cur)
			lastNet = cur
			nextSweep, backoff = time.Time{}, 30*time.Second
			go a.sweep()
			select {
			case a.netKick <- struct{}{}:
			default:
			}
			select {
			case a.tsKick <- struct{}{}:
			default:
			}
		}
		type target struct {
			addr string
			port int
		}
		var targets []target
		missing := false
		a.mu.Lock()
		for _, p := range a.peers {
			if !p.Paired {
				continue
			}
			if !p.online() {
				missing = true
			}
			if p.Addr != "" && time.Since(p.LastSeen) > 5*time.Second {
				targets = append(targets, target{p.Addr, p.Port})
				// Not answering at its last address: try the others it used recently.
				for _, k := range p.Known {
					if k != p.Addr && p.Port > 0 {
						targets = append(targets, target{k, p.Port})
					}
				}
			}
		}
		if len(a.cfg.Peers) == 0 {
			missing = true
		}
		seeds := append([]string(nil), a.cfg.Seeds...)
		a.mu.Unlock()
		for _, s := range seeds {
			host, ps, err := net.SplitHostPort(s)
			if err != nil {
				continue
			}
			port, _ := strconv.Atoi(ps)
			targets = append(targets, target{host, port})
		}
		for _, t := range targets {
			go a.hello(t.addr, t.port)
		}
		if missing && time.Now().After(nextSweep) {
			go a.sweep()
			nextSweep = time.Now().Add(backoff)
			if backoff < 5*time.Minute {
				backoff *= 2
			}
		} else if !missing {
			backoff = 30 * time.Second
			nextSweep = time.Time{}
		}
		if len(seeds) > 0 && !missing {
			a.mu.Lock()
			a.cfg.Seeds = nil
			a.mu.Unlock()
			a.saveConfig()
		}
	}
}

// sweep probes every address of the local /24 (or smaller) networks.
func (a *Agent) sweep() {
	if os.Getenv("BEAM_NO_SWEEP") != "" {
		return
	}
	if !a.sweeping.CompareAndSwap(false, true) {
		return
	}
	defer a.sweeping.Store(false)
	mine := map[string]bool{}
	seen := map[string]bool{}
	var targets []string
	for _, n := range localNets() {
		mine[n.IP.String()] = true
		if n.IP[0] == 169 && n.IP[1] == 254 {
			continue
		}
		ones, _ := n.Mask.Size()
		if ones < 24 {
			ones = 24
		}
		base := n.IP.Mask(net.CIDRMask(ones, 32)).To4()
		v0 := uint32(base[0])<<24 | uint32(base[1])<<16 | uint32(base[2])<<8 | uint32(base[3])
		size := 1 << (32 - ones)
		for i := 1; i < size-1; i++ {
			v := v0 + uint32(i)
			ip := net.IPv4(byte(v>>24), byte(v>>16), byte(v>>8), byte(v)).String()
			if !seen[ip] {
				seen[ip] = true
				targets = append(targets, ip)
			}
		}
	}
	if len(targets) > 2048 {
		targets = targets[:2048]
	}
	client := &http.Client{Timeout: 900 * time.Millisecond, Transport: &http.Transport{
		DisableKeepAlives: true,
		DialContext:       (&net.Dialer{Timeout: 700 * time.Millisecond}).DialContext,
	}}
	sem := make(chan struct{}, 48)
	var wg sync.WaitGroup
	for _, ip := range targets {
		if mine[ip] {
			continue
		}
		select {
		case <-a.quit:
			return
		default:
		}
		wg.Add(1)
		sem <- struct{}{}
		go func(ip string) {
			defer wg.Done()
			defer func() { <-sem }()
			a.helloWith(client, ip, defaultPort)
		}(ip)
	}
	wg.Wait()
}

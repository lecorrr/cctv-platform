package onvif

import (
	"cmp"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
)

// The group and the port of WS-Discovery. The question does not leave the local network.
var everybody = &net.UDPAddr{IP: net.IPv4(239, 255, 255, 250), Port: 3702}

const probe = `<?xml version="1.0" encoding="UTF-8"?>
<e:Envelope xmlns:e="http://www.w3.org/2003/05/soap-envelope" xmlns:w="http://schemas.xmlsoap.org/ws/2004/08/addressing" ` +
	`xmlns:d="http://schemas.xmlsoap.org/ws/2005/04/discovery" xmlns:dn="http://www.onvif.org/ver10/network/wsdl">` +
	`<e:Header><w:MessageID>%s</w:MessageID><w:To e:mustUnderstand="true">urn:schemas-xmlsoap-org:ws:2005:04:discovery</w:To>` +
	`<w:Action e:mustUnderstand="true">http://schemas.xmlsoap.org/ws/2005/04/discovery/Probe</w:Action></e:Header>` +
	`<e:Body><d:Probe><d:Types>dn:NetworkVideoTransmitter</d:Types></d:Probe></e:Body></e:Envelope>`

// Found is a camera that answered. Anybody on the network can answer, so nothing in it is certain.
type Found struct {
	// The same on every network of the camera.
	ID       string
	Address  string
	Name     string
	Hardware string
}

// Discover asks the networks of this machine for cameras and collects the answers for a while.
func Discover(ctx context.Context, wait time.Duration) ([]Found, error) {
	addresses, err := localAddresses()
	if err != nil {
		return nil, err
	}
	var (
		mu    sync.Mutex
		found = map[string]Found{}
		group sync.WaitGroup
		errs  []error
	)
	for _, ip := range addresses {
		group.Go(func() {
			err := ask(ctx, ip, wait, func(f Found) {
				mu.Lock()
				defer mu.Unlock()
				found[f.ID] = f
			})
			if err != nil {
				mu.Lock()
				defer mu.Unlock()
				errs = append(errs, fmt.Errorf("search from %s: %w", ip, err))
			}
		})
	}
	group.Wait()
	if len(found) == 0 && len(errs) > 0 {
		return nil, errors.Join(errs...)
	}
	cameras := make([]Found, 0, len(found))
	for _, f := range found {
		cameras = append(cameras, f)
	}
	slices.SortFunc(cameras, func(a, b Found) int { return cmp.Compare(a.Address, b.Address) })
	return cameras, nil
}

func localAddresses() ([]net.IP, error) {
	interfaces, err := net.Interfaces()
	if err != nil {
		return nil, fmt.Errorf("read the networks of this machine: %w", err)
	}
	var addresses []net.IP
	for _, i := range interfaces {
		if i.Flags&net.FlagUp == 0 || i.Flags&net.FlagMulticast == 0 || i.Flags&net.FlagLoopback != 0 {
			continue
		}
		own, err := i.Addrs()
		if err != nil {
			return nil, fmt.Errorf("read the addresses of %s: %w", i.Name, err)
		}
		for _, a := range own {
			if network, ok := a.(*net.IPNet); ok && network.IP.To4() != nil {
				addresses = append(addresses, network.IP)
			}
		}
	}
	if len(addresses) == 0 {
		return nil, errors.New("this machine is in no network")
	}
	return addresses, nil
}

// ask sends the question from one address, which also chooses the network that it goes to.
func ask(ctx context.Context, from net.IP, wait time.Duration, report func(Found)) error {
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: from})
	if err != nil {
		return err
	}
	defer conn.Close()
	defer context.AfterFunc(ctx, func() { _ = conn.Close() })()
	id := "uuid:" + uuid.NewString()
	if _, err := conn.WriteToUDP(fmt.Appendf(nil, probe, id), everybody); err != nil {
		return err
	}
	if err := conn.SetReadDeadline(time.Now().Add(wait)); err != nil {
		return err
	}
	buffer := make([]byte, 64<<10)
	for {
		n, _, err := conn.ReadFromUDP(buffer)
		if errors.Is(err, os.ErrDeadlineExceeded) {
			return nil
		}
		if err != nil {
			return err
		}
		if f, ok := parseMatch(buffer[:n], id); ok {
			report(f)
		}
	}
}

func parseMatch(data []byte, question string) (Found, bool) {
	var answer struct {
		RelatesTo string `xml:"Header>RelatesTo"`
		Match     struct {
			ID     string `xml:"EndpointReference>Address"`
			Scopes string
			XAddrs string
		} `xml:"Body>ProbeMatches>ProbeMatch"`
	}
	if err := xml.Unmarshal(data, &answer); err != nil || strings.TrimSpace(answer.RelatesTo) != question {
		return Found{}, false
	}
	// A camera with several addresses lists them, IPv6 too.
	addresses := strings.Fields(answer.Match.XAddrs)
	if len(addresses) == 0 {
		return Found{}, false
	}
	f := Found{ID: strings.TrimSpace(answer.Match.ID), Address: addresses[0]}
	for _, address := range addresses {
		if !strings.Contains(address, "[") {
			f.Address = address
			break
		}
	}
	for scope := range strings.FieldsSeq(answer.Match.Scopes) {
		kind, value, ok := strings.Cut(strings.TrimPrefix(scope, "onvif://www.onvif.org/"), "/")
		if !ok {
			continue
		}
		if text, err := url.PathUnescape(value); err == nil {
			value = text
		}
		switch kind {
		case "name":
			f.Name = value
		case "hardware":
			f.Hardware = value
		}
	}
	return f, true
}

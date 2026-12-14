package main

import (
	"context"
	"encoding/json"
	"log/slog"
	"net"
	"net/http"

	"github.com/wslkit/skrog/internal/doctor"
	"github.com/wslkit/skrog/internal/pipeproxy"
)

// dockerNetworks lists the engine networks' IPv4 subnets for doctor's
// overlap check (#540), over the engine API like publishedPorts. Nil when
// the engine does not answer: that is reported elsewhere.
func dockerNetworks(dialer pipeproxy.Dialer, log *slog.Logger) func(context.Context) []doctor.DockerNetwork {
	client := &http.Client{
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				rwc, err := dialer.Dial(ctx)
				if err != nil {
					return nil, err
				}
				return rwcConn{rwc}, nil
			},
			DisableKeepAlives: true,
		},
	}
	return func(ctx context.Context) []doctor.DockerNetwork {
		ctx, cancel := context.WithTimeout(ctx, publishedPortsTimeout)
		defer cancel()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://engine/v1.44/networks", nil)
		if err != nil {
			return nil
		}
		resp, err := client.Do(req)
		if err != nil {
			if log != nil {
				log.Debug("could not list networks", "error", err)
			}
			return nil
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return nil
		}
		var nets []engineNetwork
		if err := json.NewDecoder(resp.Body).Decode(&nets); err != nil {
			return nil
		}
		return networkSubnets(nets)
	}
}

// engineNetwork is the part of GET /networks the check reads.
type engineNetwork struct {
	Name   string `json:"Name"`
	Driver string `json:"Driver"`
	IPAM   struct {
		Config []struct {
			Subnet string `json:"Subnet"`
		} `json:"Config"`
	} `json:"IPAM"`
}

// networkSubnets keeps the IPv4 subnets; host, none and IPv6-only networks
// have nothing to overlap.
//
// macvlan and ipvlan networks are left out too: they put containers on a
// real network, so their subnet is that network's on purpose, and flagging
// it as a clash with the route Windows has to it would be a false alarm.
func networkSubnets(nets []engineNetwork) []doctor.DockerNetwork {
	var out []doctor.DockerNetwork
	for _, n := range nets {
		if n.Driver == "macvlan" || n.Driver == "ipvlan" {
			continue
		}
		for _, c := range n.IPAM.Config {
			if ip, _, err := net.ParseCIDR(c.Subnet); err == nil && ip.To4() != nil {
				out = append(out, doctor.DockerNetwork{Name: n.Name, Subnet: c.Subnet})
			}
		}
	}
	return out
}

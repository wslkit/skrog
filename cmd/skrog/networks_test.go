package main

import (
	"encoding/json"
	"testing"
)

func TestNetworkSubnetsKeepsIPv4Only(t *testing.T) {
	var nets []engineNetwork
	body := `[
		{"Name":"bridge","IPAM":{"Config":[{"Subnet":"172.17.0.0/16"}]}},
		{"Name":"host","IPAM":{"Config":[]}},
		{"Name":"dual","IPAM":{"Config":[{"Subnet":"fd00:1::/64"},{"Subnet":"172.20.0.0/16"}]}},
		{"Name":"lan","Driver":"macvlan","IPAM":{"Config":[{"Subnet":"192.168.1.0/24"}]}},
		{"Name":"lan2","Driver":"ipvlan","IPAM":{"Config":[{"Subnet":"192.168.2.0/24"}]}}
	]`
	if err := json.Unmarshal([]byte(body), &nets); err != nil {
		t.Fatal(err)
	}
	got := networkSubnets(nets)
	if len(got) != 2 || got[0].Name != "bridge" || got[1].Subnet != "172.20.0.0/16" {
		t.Errorf("networkSubnets = %+v", got)
	}
}

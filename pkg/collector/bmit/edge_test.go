// resource-pricing: a public dataset of cloud and hardware list prices.
// Copyright (C) 2026 DC3 Network Inc.
//
// This program is free software: you can redistribute it and/or modify
// it under the terms of the GNU Affero General Public License as published
// by the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.
//
// This program is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
// GNU Affero General Public License for more details.
//
// You should have received a copy of the GNU Affero General Public License
// along with this program.  If not, see <https://www.gnu.org/licenses/>.
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package bmit

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/dc3-network/resource-pricing/pkg/collector"
)

// standard is a server as the calculator declares it.
func standard() server {
	return server{Name: "Standard Server", Price12: json.Number("835"), Details: details{RAM: "32GB", LocalStorage: "2x HPE 240GB SATA Read Intensive SSD", Processor: "Intel Xeon 6515P 2.3GHz 16-core 150W Processor"}}
}

func TestServers(t *testing.T) {
	page := "<script>\n\tconst servers = [{\"name\":\"Standard Server\",\"price12\":835,\"price24\":650,\"details\":{\"ram\":\"32GB\"}}] \n\tconst additionalDisks = []\n</script>"
	got, sErr := servers([]byte(page))

	if sErr != nil || len(got) != 1 || got[0].Name != "Standard Server" || got[0].Price12 != "835" || got[0].Details.RAM != "32GB" {
		t.Fatalf("got %+v %v", got, sErr)
	}

	// A page without the declaration has changed format; a declaration that is not JSON does not decode.
	if _, err := servers([]byte("<script>const plans = []</script>")); err == nil || err.Error() != collector.ClassFormat {
		t.Errorf("no declaration: %v", err)
	}

	if _, err := servers([]byte("const servers = [{name: 'Standard'}]")); err == nil || err.Error() != collector.ClassDecode {
		t.Errorf("not JSON: %v", err)
	}
}

func TestOffers(t *testing.T) {
	advanced := standard()
	advanced.Name = "Advanced Server"

	res, oErr := offers([]server{standard(), advanced})

	if oErr != nil || len(res.Offers) != 6 {
		t.Fatalf("got %v %v", res, oErr)
	}

	// Fewer servers than today's, or a server that does not resolve, fails the source.
	bad := map[string][]server{
		"one server":      {standard()},
		"duplicate name":  {standard(), standard()},
		"no name":         {standard(), {Price12: "835", Details: standard().Details}},
		"no price":        {standard(), {Name: "Advanced Server", Details: standard().Details}},
		"zero price":      {standard(), {Name: "Advanced Server", Price12: "0", Details: standard().Details}},
		"processor":       {standard(), {Name: "Advanced Server", Price12: "985", Details: details{RAM: "32GB", LocalStorage: "240GB SSD", Processor: "Intel Xeon 6515P"}}},
		"ram":             {standard(), {Name: "Advanced Server", Price12: "985", Details: details{RAM: "lots", LocalStorage: "240GB SSD", Processor: standard().Details.Processor}}},
		"storage unit":    {standard(), {Name: "Advanced Server", Price12: "985", Details: details{RAM: "32GB", LocalStorage: "2x 240 PB", Processor: standard().Details.Processor}}},
		"storage missing": {standard(), {Name: "Advanced Server", Price12: "985", Details: details{RAM: "32GB", Processor: standard().Details.Processor}}},
	}

	for name, list := range bad {
		if _, err := offers(list); err == nil || err.Error() != collector.ClassFormat {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestResources(t *testing.T) {
	cases := []struct {
		d                     details
		vcpu, memory, storage float64
	}{
		{standard().Details, 16, 29.802322387695312, 480},
		{details{RAM: "128GB", LocalStorage: "HPE 1.2TB SAS 12G HDD", Processor: "2x Intel Xeon 6515P 2.3GHz 16-core 150W Processor"}, 32, 119.20928955078125, 1200},
		{details{RAM: "64 GiB", LocalStorage: "4x 960GB NVMe", Processor: "AMD EPYC 9124 3.0GHz 16-core 200W Processor"}, 16, 64, 3840},
	}

	for _, c := range cases {
		r, ok := resources(c.d)

		if !ok || r.GetVcpu() != c.vcpu || r.GetMemoryGib() != c.memory || r.GetStorageGb() != c.storage {
			t.Errorf("%+v: got %v %v", c.d, r, ok)
		}
	}

	if r, ok := resources(details{RAM: "32GB", LocalStorage: "240GB", Processor: "Intel Xeon 6515P 2.3GHz 0-core"}); ok {
		t.Errorf("zero cores: %v", r)
	}
}

func TestTrimFixture(t *testing.T) {
	req, _ := http.NewRequest(http.MethodGet, pageURL, nil)
	body := "<html><head></head><body><script>\n\tconst servers = [{\"name\":\"S\"}] \n\tconst additionalDisks = []\n</script></body></html>"
	got, tErr := (&Collector{}).TrimFixture(req, []byte(body))

	if tErr != nil || string(got) != "<script>\n\tconst servers = [{\"name\":\"S\"}] \n</script>\n" {
		t.Fatalf("got %q %v", got, tErr)
	}

	if _, err := (&Collector{}).TrimFixture(req, []byte("<html></html>")); err == nil {
		t.Fatal("trimmed a page without servers")
	}
}

package portal

import "testing"

func TestGatewayURLPreservesTransport(t *testing.T) {
	for _, base := range []string{"http://relay.example:8317", "http://[::1]:8317/relay", "https://relay.example"} {
		client, err := New(base + "/manage/apikey-lookup/")
		if err != nil {
			t.Fatal(err)
		}
		if got := client.GatewayURL(); got != base+"/v1/" {
			t.Errorf("unexpected gateway URL %q for %q", got, base)
		}
	}
	for _, raw := range []string{"relay.example", "ftp://relay.example", "http:///relay", "http://user@relay.example", "http://relay.example?query", "http://relay.example#fragment"} {
		if _, err := New(raw); err == nil {
			t.Errorf("accepted invalid portal URL %q", raw)
		}
	}
}

package provisioner

import (
	"reflect"
	"testing"
)

func TestParseMetadataRedirects(t *testing.T) {
	rules := `-P OUTPUT ACCEPT
-A OUTPUT -d 169.254.169.254/32 -p tcp -m tcp --dport 80 -j DNAT --to-destination 206.223.239.230:50081
-A PREROUTING -d 169.254.169.254/32 -j DNAT --to-destination 206.223.239.230
-A PREROUTING -d 203.0.113.5/32 -p tcp -j DNAT --to-destination 172.16.0.9:80
-A POSTROUTING -s 172.16.0.0/24 -o eno1 -j MASQUERADE`
	got := parseMetadataRedirects(rules)
	want := []string{"206.223.239.230/32"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("parseMetadataRedirects = %v, want %v", got, want)
	}
}

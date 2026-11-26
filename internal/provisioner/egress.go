package provisioner

import (
	"fmt"
	"net"
	"os/exec"
	"strings"
)

// Guest egress firewall. Guests get the public internet through the host's
// MASQUERADE and nothing else: no private or link-local networks the host can
// route to (the provider VPC, the tailnet, cloud metadata), and no service
// listening on the host itself beyond DNS on the bridge gateway.
//
// Forwarded traffic and traffic addressed to the host take different chains,
// so both need a rule: a guest dialing 172.16.0.1:8080 or the host's public
// IP is INPUT, never FORWARD. Firecracker's own MMDS (169.254.169.254 inside
// the guest) is answered by the VMM before a frame reaches the tap, so it is
// unaffected and stays reachable — it carries only the guest's own identity.
const (
	egressChain = "SANDBOX-EGRESS"
	inputChain  = "SANDBOX-INPUT"
)

// blockedEgressCIDRs are destinations a guest may never reach via the host.
var blockedEgressCIDRs = []string{
	"0.0.0.0/8",
	"10.0.0.0/8",
	"100.64.0.0/10", // CGNAT, incl. Tailscale
	"127.0.0.0/8",
	"169.254.0.0/16",
	"172.16.0.0/12",
	"192.168.0.0/16",
	"224.0.0.0/4",
	"240.0.0.0/4",
}

const rejectWith = "icmp-admin-prohibited"

// ensureEgressFirewall (re)builds both chains and makes them the first rule
// for the bridge in FORWARD and INPUT. extraDeny adds host-specific
// destinations, e.g. a metadata service the provider serves on a public IP.
func ensureEgressFirewall(bridge, gatewayIP string, extraDeny []string) error {
	var egress [][]string
	egress = append(egress,
		[]string{"-m", "conntrack", "--ctstate", "RELATED,ESTABLISHED", "-j", "RETURN"},
		// Guest-to-guest is the inter-guest rule's decision, not this chain's.
		[]string{"-o", bridge, "-j", "RETURN"},
	)
	for _, cidr := range append(append([]string{}, blockedEgressCIDRs...), extraDeny...) {
		egress = append(egress, []string{"-d", cidr, "-j", "REJECT", "--reject-with", rejectWith})
	}
	input := [][]string{
		{"-m", "conntrack", "--ctstate", "RELATED,ESTABLISHED", "-j", "ACCEPT"},
		{"-d", gatewayIP, "-p", "udp", "--dport", "53", "-j", "ACCEPT"},
		{"-d", gatewayIP, "-p", "tcp", "--dport", "53", "-j", "ACCEPT"},
		{"-j", "REJECT", "--reject-with", rejectWith},
	}
	if err := rebuildChain(egressChain, egress); err != nil {
		return err
	}
	if err := rebuildChain(inputChain, input); err != nil {
		return err
	}
	if err := ensureFirstJump("FORWARD", bridge, egressChain); err != nil {
		return err
	}
	return ensureFirstJump("INPUT", bridge, inputChain)
}

func rebuildChain(chain string, rules [][]string) error {
	if exec.Command("iptables", "-n", "-L", chain).Run() != nil {
		if out, err := exec.Command("iptables", "-N", chain).CombinedOutput(); err != nil {
			return fmt.Errorf("iptables -N %s: %w: %s", chain, err, out)
		}
	}
	if out, err := exec.Command("iptables", "-F", chain).CombinedOutput(); err != nil {
		return fmt.Errorf("iptables -F %s: %w: %s", chain, err, out)
	}
	for _, rule := range rules {
		args := append([]string{"-A", chain}, rule...)
		if out, err := exec.Command("iptables", args...).CombinedOutput(); err != nil {
			return fmt.Errorf("iptables %v: %w: %s", args, err, out)
		}
	}
	return nil
}

// ensureFirstJump leaves exactly one `-i bridge -j chain` jump, at position 1,
// so no earlier ACCEPT can bypass it.
func ensureFirstJump(parent, bridge, chain string) error {
	if err := removeIptablesRule([]string{parent, "-i", bridge, "-j", chain}); err != nil {
		return err
	}
	if out, err := exec.Command("iptables", "-I", parent, "1", "-i", bridge, "-j", chain).CombinedOutput(); err != nil {
		return fmt.Errorf("iptables -I %s 1 -j %s: %w: %s", parent, chain, err, out)
	}
	return nil
}

// metadataRedirectTargets finds where the host's nat table redirects
// link-local metadata traffic (some bare-metal providers DNAT
// 169.254.169.254 to a metadata server on a routable address). Blocking
// 169.254.0.0/16 alone would leave that server reachable by its real address.
func metadataRedirectTargets() []string {
	out, err := exec.Command("iptables", "-t", "nat", "-S").Output()
	if err != nil {
		return nil
	}
	return parseMetadataRedirects(string(out))
}

func parseMetadataRedirects(rules string) []string {
	_, linkLocal, _ := net.ParseCIDR("169.254.0.0/16")
	seen := map[string]bool{}
	var targets []string
	for _, line := range strings.Split(rules, "\n") {
		f := strings.Fields(line)
		var dst, to string
		for i := 0; i+1 < len(f); i++ {
			switch f[i] {
			case "-d":
				dst = f[i+1]
			case "--to-destination":
				to = f[i+1]
			}
		}
		if dst == "" || to == "" {
			continue
		}
		dstIP, _, err := net.ParseCIDR(dst)
		if err != nil {
			dstIP = net.ParseIP(dst)
		}
		if dstIP == nil || !linkLocal.Contains(dstIP) {
			continue
		}
		host := to
		if h, _, err := net.SplitHostPort(to); err == nil {
			host = h
		}
		if ip := net.ParseIP(strings.SplitN(host, "-", 2)[0]); ip != nil && ip.To4() != nil {
			cidr := ip.String() + "/32"
			if !seen[cidr] {
				seen[cidr] = true
				targets = append(targets, cidr)
			}
		}
	}
	return targets
}

package kernel

import "testing"

func TestBindIPScopedToDirectOutbounds(t *testing.T) {
	for _, kt := range []string{TypeXray, TypeSingbox} {
		t.Run(kt, func(t *testing.T) {
			a := splitInbound()
			a.OutboundBindIP = "192.0.2.5"
			b := a
			b.ID, b.Port, b.Split, b.OutboundBindIP = 2, 8998, nil, "2001:db8::5"
			c := b
			c.ID, c.Port, c.OutboundBindIP = 3, 8999, ""
			cfg := renderJSON(t, kt, []Inbound{a, b, c})
			for _, tc := range []struct{ prefix, addr, key string }{
				{"ipv4-in-1-", a.OutboundBindIP, "inet4_bind_address"},
				{"ipv6-in-2-", b.OutboundBindIP, "inet6_bind_address"},
			} {
				key := tc.key
				if kt == TypeXray {
					key = "sendThrough"
				}
				for _, suffix := range []string{"direct", "flux-u7"} {
					ob := outboundByTag(cfg, tc.prefix+suffix)
					if ob == nil || ob[key] != tc.addr {
						t.Fatalf("missing direct binding for %s%s: %v", tc.prefix, suffix, ob)
					}
					if suffix == "flux-u7" {
						mark := ob["routing_mark"]
						if kt == TypeXray {
							mark = ob["streamSettings"].(map[string]interface{})["sockopt"].(map[string]interface{})["mark"]
						}
						if mark != float64(UserMark(7)) {
							t.Fatal("lost user accounting mark")
						}
					}
				}
			}
			for _, tag := range []string{"direct", "flux-u7", "via-1-s1", "via-2"} {
				ob := outboundByTag(cfg, tag)
				if ob == nil {
					continue
				}
				if ob["sendThrough"] != nil || ob["inet4_bind_address"] != nil || ob["inet6_bind_address"] != nil {
					t.Fatalf("unexpected bind on %s: %v", tag, ob)
				}
			}
		})
	}
	for _, input := range []string{"0.0.0.0", "::", "example.com", "192.0.2.1:80", "::ffff:192.0.2.3", "224.0.0.1", "fe80::1%eth0"} {
		if _, err := DirectIPPolicy(TypeXray, "auto", input); err == nil {
			t.Errorf("invalid IP %s accepted", input)
		}
	}
	for _, policy := range []string{OutboundIPv6Only, OutboundPreferIPv6, OutboundPreferIPv4} {
		if _, err := DirectIPPolicy(TypeSingbox, policy, "192.0.2.5"); err == nil {
			t.Error("conflicting strategy accepted", policy)
		}
	}
	if _, err := DirectIPPolicy(TypeMieru, "auto", "192.0.2.4"); err == nil {
		t.Fatal("unsupported kernel accepted")
	}
}

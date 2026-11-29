package remote

import (
	"testing"

	"github.com/ChahwanSong/adhoc/internal/paths"
)

func TestInventoryPaths(t *testing.T) {
	cases := []struct {
		name          string
		env           map[string]string
		wantSSH, want string
		wantErr       bool
	}{
		{
			name:    "defaults",
			env:     map[string]string{"HOME": "/home/u"},
			wantSSH: "/home/u/.ssh/config", want: "/home/u/.config/adhoc/hosts.toml",
		},
		{
			name:    "overrides",
			env:     map[string]string{"HOME": "/home/u", EnvSSHConfig: "/t/ssh_config/", EnvHosts: "/t/hosts.toml"},
			wantSSH: "/t/ssh_config", want: "/t/hosts.toml",
		},
		{
			name:    "none disables ssh config",
			env:     map[string]string{"HOME": "/home/u", EnvSSHConfig: "none"},
			wantSSH: "", want: "/home/u/.config/adhoc/hosts.toml",
		},
		{
			name:    "ADHOC_HOME isolates from ~/.ssh",
			env:     map[string]string{"HOME": "/home/u", "ADHOC_HOME": "/iso"},
			wantSSH: "/iso/config/ssh_config", want: "/iso/config/hosts.toml",
		},
		{
			name:    "relative ssh override",
			env:     map[string]string{"HOME": "/home/u", EnvSSHConfig: "rel/config"},
			wantErr: true,
		},
		{
			name:    "relative hosts override",
			env:     map[string]string{"HOME": "/home/u", EnvHosts: "hosts.toml"},
			wantErr: true,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			getenv := func(k string) string { return c.env[k] }
			p, err := paths.Resolve(getenv)
			if err != nil {
				t.Fatal(err)
			}
			ssh, hosts, err := InventoryPaths(p, getenv)
			if c.wantErr {
				if err == nil {
					t.Fatalf("want error, got %q %q", ssh, hosts)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if ssh != c.wantSSH || hosts != c.want {
				t.Errorf("got (%q, %q), want (%q, %q)", ssh, hosts, c.wantSSH, c.want)
			}
		})
	}
}

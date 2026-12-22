package ssh

import (
	"fmt"

	"github.com/kakwa/strangsible/config"
)

// BuildMulti creates one SSH manager per playbook and a dispatcher over them.
// keyProviders adds per-scope signer providers; hostKeyDB may be nil.
func BuildMulti(projects []cfg.ProjectConfig, keyProviders map[string]SignerProvider, hostKeyDB HostKeyDB) (*Multi, error) {
	managers := map[string]*Manager{}
	for _, t := range projects {
		for _, pb := range t.Playbooks {
			var opts []ManagerOption
			if provider, ok := keyProviders[pb.SSHKey()]; ok && provider != nil {
				opts = append(opts, WithSigners(provider))
			}
			opts = append(opts, WithHostKeys(hostKeyDB, t.Name))
			mgr, err := New(pb.Options.SSH, opts...)
			if err != nil {
				return nil, fmt.Errorf("project %q playbook %q: %w", t.Name, pb.Name, err)
			}
			managers[pb.SSHKey()] = mgr
		}
	}
	return NewMulti(managers), nil
}

package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/kakwa/strangsible/auth"
	"github.com/kakwa/strangsible/config"
	"github.com/kakwa/strangsible/model"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func TestSeed(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "Seed Suite")
}

type datasetCounts struct {
	projects  int
	hosts     int
	runs      int
	failed    int
	passwords map[string]bool
}

func openAndList(ctx context.Context, dsn string) (datasetCounts, error) {
	var out datasetCounts
	d, err := store.Open(ctx, dsn)
	if err != nil {
		return out, err
	}
	defer d.Close()
	hosts, err := d.ListHosts(ctx)
	if err != nil {
		return out, err
	}
	runs, err := d.ListRuns(ctx, 0)
	if err != nil {
		return out, err
	}
	projects := map[string]struct{}{}
	for _, h := range hosts {
		projects[h.Project] = struct{}{}
	}
	for _, r := range runs {
		if !r.Success {
			out.failed++
		}
	}
	out.projects, out.hosts, out.runs = len(projects), len(hosts), len(runs)

	users, err := d.Users().ListUsers(ctx)
	if err != nil {
		return out, err
	}
	out.passwords = map[string]bool{}
	for _, u := range users {
		out.passwords[u.Name] = auth.VerifyPassword(u.Hash, u.Name)
	}
	return out, nil
}

func testOptions() options {
	return options{
		DSN: "unused", Seed: 1,
		ProjectsMin: 5, ProjectsMax: 10,
		PlaybooksMin: 1, PlaybooksMax: 5,
		HostsMin: 5, HostsMax: 1000,
		RunsMin: 2, RunsMax: 5,
		FailureRate: 0.25,
	}
}

var _ = Describe("Plan", func() {
	It("keeps the number of projects within the requested range", func() {
		o := testOptions()
		Expect(o.validate()).To(Succeed())
		specs := plan(o)
		Expect(len(specs)).To(BeNumerically(">=", o.ProjectsMin))
		Expect(len(specs)).To(BeNumerically("<=", o.ProjectsMax))
	})

	It("generates unique project names with playbooks and hosts in range", func() {
		o := testOptions()
		Expect(o.validate()).To(Succeed())
		specs := plan(o)
		seen := map[string]struct{}{}
		for _, project := range specs {
			Expect(seen).NotTo(HaveKey(project.Name), "duplicate project name %q in plan", project.Name)
			seen[project.Name] = struct{}{}
			Expect(len(project.Playbooks)).To(BeNumerically(">=", o.PlaybooksMin))
			Expect(len(project.Playbooks)).To(BeNumerically("<=", o.PlaybooksMax))
			Expect(len(project.Hosts)).To(BeNumerically(">=", o.HostsMin))
			Expect(len(project.Hosts)).To(BeNumerically("<=", o.HostsMax))
		}
	})

	It("keeps both ends of the host range in every plan", func() {
		o := testOptions()
		Expect(o.validate()).To(Succeed())
		specs := plan(o)
		Expect(len(specs[0].Hosts)).To(Equal(o.HostsMin))
		Expect(len(specs[len(specs)-1].Hosts)).To(Equal(o.HostsMax))
	})

	It("is reproducible for a fixed seed and different for another seed", func() {
		o := testOptions()
		Expect(o.validate()).To(Succeed())
		specs := plan(o)
		Expect(plan(o)).To(Equal(specs))
		o.Seed++
		Expect(plan(o)).ToNot(Equal(specs))
	})
})

var _ = Describe("Seed", func() {
	It("writes a loadable server and project config that mirrors the plan", func() {
		ctx := context.Background()
		o := testOptions()
		o.DSN = filepath.Join(GinkgoT().TempDir(), "seed.db")
		o.ConfigDir = filepath.Join(GinkgoT().TempDir(), "config")
		o.ProjectsMin, o.ProjectsMax = 2, 2
		o.PlaybooksMin, o.PlaybooksMax = 2, 2
		o.HostsMin, o.HostsMax = 5, 5
		o.RunsMin, o.RunsMax = 1, 1

		Expect(seed(ctx, o)).To(Succeed())
		conf, err := cfg.Load(filepath.Join(o.ConfigDir, "server.yml"), filepath.Join(o.ConfigDir, "project.yml"))
		Expect(err).NotTo(HaveOccurred())
		Expect(conf.Server.Database.DSN).To(Equal(o.DSN))
		Expect(conf.Server.Schedule).To(Equal("@every 87600h"))

		specs := plan(o)
		Expect(conf.Projects).To(HaveLen(len(specs)))
		byName := make(map[string]projectSpec, len(specs))
		for _, s := range specs {
			byName[s.Name] = s
		}
		for _, got := range conf.Projects {
			want, ok := byName[got.Name]
			Expect(ok).To(BeTrue(), "unexpected project %q", got.Name)
			Expect(got.Playbooks).To(HaveLen(len(want.Playbooks)), "project %q", got.Name)
			for i, pb := range got.Playbooks {
				Expect(pb.Name).To(Equal(want.Playbooks[i].Name), "project %q playbook %d", got.Name, i)
				Expect(pb.Schedule).To(Equal("@every 87600h"), "project %q playbook %q", got.Name, pb.Name)
			}
			for _, pb := range got.Playbooks {
				_, statErr := os.Stat(filepath.Join(got.Path, pb.Playbook))
				Expect(statErr).NotTo(HaveOccurred(), "generated playbook %s/%s", got.Name, pb.Playbook)
			}
		}
	})

	It("populates the store with the planned dataset, runs and users", func() {
		ctx := context.Background()
		o := testOptions()
		o.DSN = filepath.Join(GinkgoT().TempDir(), "seed.db")
		o.ProjectsMin, o.ProjectsMax = 5, 5
		o.PlaybooksMin, o.PlaybooksMax = 1, 1
		o.HostsMin, o.HostsMax = 5, 5
		o.RunsMin, o.RunsMax = 2, 2
		o.FailureRate = 0 // only the forced first failure should fail

		Expect(seed(ctx, o)).To(Succeed())

		data, err := openAndList(ctx, o.DSN)
		Expect(err).NotTo(HaveOccurred())
		Expect(data.projects).To(Equal(5))
		Expect(data.hosts).To(Equal(25))
		Expect(data.runs).To(Equal(10))
		Expect(data.failed).To(BeNumerically(">=", 1))
		Expect(data.failed).To(BeNumerically("<", data.runs))

		Expect(data.passwords).To(HaveLen(3))
		for _, name := range []string{"admin", "one", "two"} {
			Expect(data.passwords[name]).To(BeTrue(), "user %q password is not its login", name)
		}
	})
})

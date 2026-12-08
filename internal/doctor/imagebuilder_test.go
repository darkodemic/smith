package doctor

import (
	"context"
	"strings"
	"testing"

	"github.com/darkodemic/smith/internal/hostfacts"
	"github.com/darkodemic/smith/internal/ops"
)

func builderInputs(t *testing.T, family hostfacts.Family, probe func(context.Context) (BuilderDaemon, error)) Inputs {
	t.Helper()
	f := facts(t)
	f.Family = family
	return Inputs{Facts: f, ImageBuilder: probe}
}

func TestImageBuilderPassesWhenTheOperatorDaemonAnswers(t *testing.T) {
	in := builderInputs(t, hostfacts.FamilyArch, func(context.Context) (BuilderDaemon, error) {
		return BuilderDaemon{Account: "alice", UID: 1000, Endpoint: "unix:///run/user/1000/docker.sock", ServerVersion: "29.8.1"}, nil
	})
	c := byID(Run(context.Background(), in), "image-builder")
	if c.Status != StatusPass || !strings.Contains(c.Detail, "alice") || !strings.Contains(c.Detail, "29.8.1") || !strings.Contains(c.Detail, "--from-docker unix:///run/user/1000/docker.sock") {
		t.Fatalf("image-builder = %+v", c)
	}
}

func TestImageBuilderWarnsWithTheFamilySetupToolWhenNoDaemonAnswers(t *testing.T) {
	missing := func(context.Context) (BuilderDaemon, error) {
		return BuilderDaemon{Account: "alice", UID: 1000, Endpoint: "unix:///run/user/1000/docker.sock"},
			ops.New(ops.CategoryPrecondition, "docker socket not accessible")
	}
	for family, tool := range map[hostfacts.Family]string{
		hostfacts.FamilyArch:   "/usr/local/libexec/docker-rootless/dockerd-rootless-setuptool.sh",
		hostfacts.FamilyDebian: "/usr/bin/dockerd-rootless-setuptool.sh",
	} {
		c := byID(Run(context.Background(), builderInputs(t, family, missing)), "image-builder")
		if c.Status != StatusWarn || !strings.Contains(c.Remediation, tool+" install") || !strings.Contains(c.Remediation, "not as root") {
			t.Errorf("%s: image-builder = %+v", family, c)
		}
	}
}

func TestImageBuilderWarnsOnARefusedDaemon(t *testing.T) {
	in := builderInputs(t, hostfacts.FamilyArch, func(context.Context) (BuilderDaemon, error) {
		return BuilderDaemon{Account: "alice", Endpoint: "unix:///run/user/1000/docker.sock"},
			ops.New(ops.CategoryPolicy, "docker daemon is not rootless")
	})
	c := byID(Run(context.Background(), in), "image-builder")
	if c.Status != StatusWarn || !strings.Contains(c.Detail, "not rootless") || !strings.Contains(c.Remediation, "rootful") {
		t.Fatalf("image-builder = %+v", c)
	}
}

func TestImageBuilderIsSkippedWithoutAProbe(t *testing.T) {
	if c := byID(Run(context.Background(), builderInputs(t, hostfacts.FamilyArch, nil)), "image-builder"); c.Status != "MISSING" {
		t.Fatalf("a nil probe must not add a row: %+v", c)
	}
}

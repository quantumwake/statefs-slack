package core_test

import (
	"testing"

	"github.com/quantumwake/statefs-slack/internal/core"
	"github.com/quantumwake/statefs-slack/internal/core/coretest"
)

func TestFakePeopleConformance(t *testing.T) {
	coretest.People(t, func(*testing.T) coretest.PeopleEnv {
		orgs := core.NewFakeOrgs()
		return coretest.PeopleEnv{O: orgs, P: core.NewFakePeople(orgs)}
	})
}

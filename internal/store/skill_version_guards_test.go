package store

import (
	"testing"

	"github.com/verdantflarehub/verdantflare-service-control/internal/domain"
)

func TestLegacySkillWithdrawalRequiresExactPointerSet(t *testing.T) {
	current := []domain.SkillVersionPointer{{SkillID: "vf-a", Revision: 3}, {SkillID: "vf-b", Revision: 7}}
	stop := true
	valid := domain.LegacySkillReleaseOperation{StopAffected: &stop, ExpectedAffectedPointers: []domain.SkillPointerExpectation{{SkillID: "vf-b", Revision: 7}, {SkillID: "vf-a", Revision: 3}}}
	if err := matchAffectedPointers(valid, current); err != nil {
		t.Fatal(err)
	}
	for _, input := range []domain.LegacySkillReleaseOperation{
		{},
		{StopAffected: &stop},
		{StopAffected: &stop, ExpectedAffectedPointers: []domain.SkillPointerExpectation{{SkillID: "vf-a", Revision: 3}, {SkillID: "vf-a", Revision: 3}}},
		{StopAffected: &stop, ExpectedAffectedPointers: []domain.SkillPointerExpectation{{SkillID: "vf-a", Revision: 3}, {SkillID: "vf-b", Revision: 6}}},
	} {
		err := matchAffectedPointers(input, current)
		failure, ok := err.(*domain.Error)
		if !ok || failure.Status != 409 || failure.Details == nil {
			t.Fatalf("missing conflict and affected-set evidence: %v", err)
		}
	}
	if err := matchAffectedPointers(domain.LegacySkillReleaseOperation{}, nil); err != nil {
		t.Fatal(err)
	}
}

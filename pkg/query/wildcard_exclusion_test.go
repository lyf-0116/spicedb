package query

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/authzed/spicedb/internal/caveats"
	"github.com/authzed/spicedb/pkg/genutil/slicez"
	"github.com/authzed/spicedb/pkg/tuple"
)

func concreteSubjectPath(resourceType, resourceID, relation, subjectType, subjectID string) *Path {
	return &Path{
		Resource: NewObject(resourceType, resourceID),
		Relation: relation,
		Subject: ObjectAndRelation{
			ObjectType: subjectType,
			ObjectID:   subjectID,
			Relation:   tuple.Ellipsis,
		},
	}
}

func wildcardWithExclusions(resourceType, resourceID, relation, subjectType string, excludedIDs ...string) *Path {
	p := wildcardPath(resourceType, resourceID, relation, subjectType)
	for _, id := range excludedIDs {
		p.ExcludedSubjects = append(p.ExcludedSubjects, concreteSubjectPath(resourceType, resourceID, relation, subjectType, id))
	}
	return p
}

// TestPathMergeExcludedSubjects exercises mergeFrom's handling of ExcludedSubjects
// for wildcard paths with identical endpoints but different exclusion lists. Union
// (MergeOr) must intersect the exclusion sets rather than piling them together, and
// the result must not depend on which side is merged first.
func TestPathMergeExcludedSubjects(t *testing.T) {
	t.Run("MergeOr_DifferentExclusions_DropsThem", func(t *testing.T) {
		// {* - [alice]} | {* - [bob]} => {*}: each branch grants the subject the
		// other excludes, so neither exclusion survives the union.
		first := wildcardWithExclusions("document", "doc1", "view", "user", "alice")
		second := wildcardWithExclusions("document", "doc1", "view", "user", "bob")

		merged, err := first.MergeOr(second)
		require.NoError(t, err)
		require.Equal(t, tuple.PublicWildcard, merged.Subject.ObjectID)
		require.Empty(t, merged.ExcludedSubjects)
	})

	t.Run("MergeOr_DifferentExclusions_Reversed_SameResult", func(t *testing.T) {
		// Same endpoints, same exclusion lists, opposite merge order: the
		// conclusion must not change with who is merged first.
		first := wildcardWithExclusions("document", "doc1", "view", "user", "bob")
		second := wildcardWithExclusions("document", "doc1", "view", "user", "alice")

		merged, err := first.MergeOr(second)
		require.NoError(t, err)
		require.Equal(t, tuple.PublicWildcard, merged.Subject.ObjectID)
		require.Empty(t, merged.ExcludedSubjects)
	})

	t.Run("MergeOr_UnconditionalBranch_VoidsExclusion", func(t *testing.T) {
		// {* - [alice]} | {*} => {*}: the unconditional branch grants alice, so
		// keeping the exclusion would block a subject that must be allowed.
		first := wildcardWithExclusions("document", "doc1", "view", "user", "alice")
		second := wildcardPath("document", "doc1", "view", "user")

		merged, err := first.MergeOr(second)
		require.NoError(t, err)
		require.Empty(t, merged.ExcludedSubjects)
	})

	t.Run("MergeOr_CaveatedBranch_KeepsExclusionWithNegatedCaveat", func(t *testing.T) {
		// {*}[remote] | {* - [banned]} => {* - [banned[!remote]]}: the caveated
		// branch grants the banned subject only while its caveat holds, so the
		// exclusion survives conditioned on the caveat *not* holding. Dropping
		// it would let banned subjects in via the unconditional merged wildcard.
		first := wildcardPath("document", "doc1", "view", "user")
		first.Caveat = caveats.CaveatExprForTesting("remote")
		second := wildcardWithExclusions("document", "doc1", "view", "user", "banned_user")

		merged, err := first.MergeOr(second)
		require.NoError(t, err)
		require.Len(t, merged.ExcludedSubjects, 1)
		require.Equal(t, "banned_user", merged.ExcludedSubjects[0].Subject.ObjectID)
		require.NotNil(t, merged.ExcludedSubjects[0].Caveat)

		// Merge order must not change the conclusion.
		reversed, err := second.MergeOr(first)
		require.NoError(t, err)
		require.Len(t, reversed.ExcludedSubjects, 1)
		require.Equal(t, "banned_user", reversed.ExcludedSubjects[0].Subject.ObjectID)
		require.NotNil(t, reversed.ExcludedSubjects[0].Caveat)
	})

	t.Run("MergeOr_SharedExclusion_AndsCaveats", func(t *testing.T) {
		// {* - [alice[c1]]} | {* - [alice[c2]]} => {* - [alice[c1 && c2]]}:
		// alice is excluded from the union only when both exclusions hold.
		first := wildcardWithExclusions("document", "doc1", "view", "user", "alice")
		first.ExcludedSubjects[0].Caveat = caveats.CaveatExprForTesting("c1")
		second := wildcardWithExclusions("document", "doc1", "view", "user", "alice")
		second.ExcludedSubjects[0].Caveat = caveats.CaveatExprForTesting("c2")

		merged, err := first.MergeOr(second)
		require.NoError(t, err)
		require.Len(t, merged.ExcludedSubjects, 1)
		require.Equal(t, "alice", merged.ExcludedSubjects[0].Subject.ObjectID)
		require.NotNil(t, merged.ExcludedSubjects[0].Caveat)
	})

	t.Run("MergeOr_SharedExclusion_OneUnconditional_WeakensToOtherCaveat", func(t *testing.T) {
		// {* - [alice]} | {* - [alice[c2]]} => {* - [alice[c2]]}: alice is
		// excluded from the union only while *both* exclusions hold, and the
		// unconditional one always holds, so the merged exclusion reduces to c2.
		first := wildcardWithExclusions("document", "doc1", "view", "user", "alice")
		second := wildcardWithExclusions("document", "doc1", "view", "user", "alice")
		second.ExcludedSubjects[0].Caveat = caveats.CaveatExprForTesting("c2")

		merged, err := first.MergeOr(second)
		require.NoError(t, err)
		require.Len(t, merged.ExcludedSubjects, 1)
		require.NotNil(t, merged.ExcludedSubjects[0].Caveat)
	})

	t.Run("MergeAnd_DifferentExclusions_UnionsThem", func(t *testing.T) {
		// {* - [alice]} & {* - [bob]} => {* - [alice, bob]}: a subject excluded
		// by either branch stays excluded from the intersection.
		first := wildcardWithExclusions("document", "doc1", "view", "user", "alice")
		second := wildcardWithExclusions("document", "doc1", "view", "user", "bob")

		merged, err := first.MergeAnd(second)
		require.NoError(t, err)
		ids := slicez.Map(merged.ExcludedSubjects, func(p *Path) string { return p.Subject.ObjectID })
		require.ElementsMatch(t, []string{"alice", "bob"}, ids)
	})

	t.Run("MergeAnd_SharedExclusion_OrCaveats", func(t *testing.T) {
		// {* - [alice]} & {* - [alice[c2]]} => {* - [alice]}: either exclusion
		// suffices, and one is unconditional, so the merged exclusion is too.
		first := wildcardWithExclusions("document", "doc1", "view", "user", "alice")
		second := wildcardWithExclusions("document", "doc1", "view", "user", "alice")
		second.ExcludedSubjects[0].Caveat = caveats.CaveatExprForTesting("c2")

		merged, err := first.MergeAnd(second)
		require.NoError(t, err)
		require.Len(t, merged.ExcludedSubjects, 1)
		require.Nil(t, merged.ExcludedSubjects[0].Caveat)
	})

	t.Run("MergeAndNot_KeepsOwnExclusions", func(t *testing.T) {
		// Subtraction cannot remove exclusions from the main path.
		first := wildcardWithExclusions("document", "doc1", "view", "user", "alice")
		second := wildcardWithExclusions("document", "doc1", "view", "user", "bob")

		merged, err := first.MergeAndNot(second)
		require.NoError(t, err)
		require.Len(t, merged.ExcludedSubjects, 1)
		require.Equal(t, "alice", merged.ExcludedSubjects[0].Subject.ObjectID)
	})
}

// TestDeduplicatePathSeq_MergesWildcardExclusions ensures that endpoint-based
// dedup (which merges via MergeOr) produces the same merged exclusions regardless
// of the order in which same-endpoint paths arrive.
func TestDeduplicatePathSeq_MergesWildcardExclusions(t *testing.T) {
	dedup := func(paths ...*Path) []*Path {
		collected, err := CollectAll(DeduplicatePathSeq(PathSeqFromSlice(paths)))
		require.NoError(t, err)
		return collected
	}

	first := wildcardWithExclusions("document", "doc1", "view", "user", "alice")
	second := wildcardWithExclusions("document", "doc1", "view", "user", "bob")

	forward := dedup(first, second)
	require.Len(t, forward, 1)
	require.Empty(t, forward[0].ExcludedSubjects)

	reversed := dedup(second, first)
	require.Len(t, reversed, 1)
	require.Empty(t, reversed[0].ExcludedSubjects)
}

func collectExclusionPaths(t *testing.T, it Iterator, resource Object) []*Path {
	t.Helper()
	ctx := NewTestContext(t)
	tripTopLevel(t, ctx, resource)
	seq, err := ctx.IterSubjects(it, resource, NoObjectFilter())
	require.NoError(t, err)
	paths, err := CollectAll(seq)
	require.NoError(t, err)
	return paths
}

// TestCollectExcludedSubjects exercises the new helper added alongside the wildcard
// refactor (exclusion.go:collectExcludedSubjects). It merges a map of exclusions
// with any previously-tracked exclusions and returns nil when both are empty.
func TestCollectExcludedSubjects(t *testing.T) {
	alice := concreteSubjectPath("document", "doc1", "banned", "user", "alice")
	bob := concreteSubjectPath("document", "doc1", "banned", "user", "bob")
	charlie := concreteSubjectPath("document", "doc1", "banned", "user", "charlie")

	t.Run("EmptyMapAndEmptyExisting_ReturnsNil", func(t *testing.T) {
		result := collectExcludedSubjects(nil, nil)
		require.Nil(t, result)
	})

	t.Run("EmptyMap_WithExisting_ReturnsNil", func(t *testing.T) {
		// When both are empty the helper short-circuits to nil; existing empty
		// slice triggers the len()==0 branch as well.
		result := collectExcludedSubjects(map[string]*Path{}, []*Path{})
		require.Nil(t, result)
	})

	t.Run("NonEmptyMap_NoExisting_ReturnsMapEntries", func(t *testing.T) {
		excludedMap := map[string]*Path{
			ObjectAndRelationKey(alice.Subject): alice,
			ObjectAndRelationKey(bob.Subject):   bob,
		}
		result := collectExcludedSubjects(excludedMap, nil)
		require.Len(t, result, 2)
		ids := slicez.Map(result, func(p *Path) string { return p.Subject.ObjectID })
		require.ElementsMatch(t, []string{"alice", "bob"}, ids)
	})

	t.Run("NonEmptyMap_WithExisting_PreservesExistingFirst", func(t *testing.T) {
		excludedMap := map[string]*Path{
			ObjectAndRelationKey(bob.Subject): bob,
		}
		existing := []*Path{charlie}
		result := collectExcludedSubjects(excludedMap, existing)
		require.Len(t, result, 2)
		// Existing items are appended first; map entries come after.
		require.Equal(t, "charlie", result[0].Subject.ObjectID)
		require.Equal(t, "bob", result[1].Subject.ObjectID)
	})
}

// TestExclusionIterator_WildcardBehavior exercises the wildcard branches of
// ExclusionIterator.IterSubjectsImpl (exclusion.go:122) via FixedIterator inputs.
// Results are collected without top-level wildcard filtering so wildcard paths
// and their ExcludedSubjects tracking can be asserted directly.
func TestExclusionIterator_WildcardBehavior(t *testing.T) {
	resource := NewObject("document", "doc1")
	rel := "view"

	concrete := func(id string) Path {
		return *concreteSubjectPath("document", "doc1", rel, "user", id)
	}
	wc := func() Path { return *wildcardPath("document", "doc1", rel, "user") }

	t.Run("ConcreteMain_WildcardExcluded_ExcludesEverything", func(t *testing.T) {
		// main={alice, bob}, excluded={*} (uncaveated): both concrete subjects
		// are excluded because combineExclusionCaveats treats "both uncaveated"
		// as a complete exclusion.
		main := NewFixedIterator(concrete("alice"), concrete("bob"))
		excluded := NewFixedIterator(wc())
		it := NewExclusionIterator(main, excluded)

		paths := collectExclusionPaths(t, it, resource)
		require.Empty(t, paths)
	})

	t.Run("WildcardMain_ConcreteExcluded_TracksExcludedSubjects", func(t *testing.T) {
		// main={*}, excluded={alice}: wildcard passes through main, and its
		// ExcludedSubjects field records alice so downstream operators (e.g.
		// nested exclusion) can "escape" alice.
		main := NewFixedIterator(wc())
		excluded := NewFixedIterator(concrete("alice"))
		it := NewExclusionIterator(main, excluded)

		paths := collectExclusionPaths(t, it, resource)
		require.Len(t, paths, 1)
		require.Equal(t, tuple.PublicWildcard, paths[0].Subject.ObjectID)
		require.Len(t, paths[0].ExcludedSubjects, 1)
		require.Equal(t, "alice", paths[0].ExcludedSubjects[0].Subject.ObjectID)
	})

	t.Run("WildcardMain_WildcardExcluded_NoEscapes_ExcludesAll", func(t *testing.T) {
		// main={*}, excluded={*}: both uncaveated wildcards cancel.
		main := NewFixedIterator(wc())
		excluded := NewFixedIterator(wc())
		it := NewExclusionIterator(main, excluded)

		paths := collectExclusionPaths(t, it, resource)
		require.Empty(t, paths)
	})

	t.Run("WildcardMain_WildcardExcludedWithEscapes_YieldsEscaped", func(t *testing.T) {
		// main={*}, excluded={* with ExcludedSubjects=[sarah]}.
		// The wildcards cancel, but sarah escapes back into the result.
		mainPath := wc()
		excludedWildcard := wc()
		sarah := concreteSubjectPath("document", "doc1", rel, "user", "sarah")
		excludedWildcard.ExcludedSubjects = []*Path{sarah}

		main := NewFixedIterator(mainPath)
		excluded := NewFixedIterator(excludedWildcard)
		it := NewExclusionIterator(main, excluded)

		paths := collectExclusionPaths(t, it, resource)
		require.Len(t, paths, 1)
		require.Equal(t, "sarah", paths[0].Subject.ObjectID)
	})

	t.Run("ConcreteMain_SpecificConcreteExcluded_AndWildcardExcluded", func(t *testing.T) {
		// main={alice, bob}, excluded={alice(caveated), *(caveated)}:
		// alice hits specific exclusion path (her caveat applied first);
		// bob falls through to wildcard exclusion branch.
		aliceCaveated := *concreteSubjectPath("document", "doc1", rel, "user", "alice")
		aliceCaveated.Caveat = caveats.CaveatExprForTesting("alice_cav")
		wildcardCaveated := wc()
		wildcardCaveated.Caveat = caveats.CaveatExprForTesting("wildcard_cav")

		main := NewFixedIterator(concrete("alice"), concrete("bob"))
		excluded := NewFixedIterator(aliceCaveated, wildcardCaveated)
		it := NewExclusionIterator(main, excluded)

		paths := collectExclusionPaths(t, it, resource)
		ids := slicez.Map(paths, func(p *Path) string { return p.Subject.ObjectID })
		// Both alice and bob survive with caveat annotations.
		require.ElementsMatch(t, []string{"alice", "bob"}, ids)
		for _, p := range paths {
			require.NotNil(t, p.Caveat, "expected caveat annotation on %s", p.Subject.ObjectID)
		}
	})
}

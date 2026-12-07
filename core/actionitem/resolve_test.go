package actionitem

import (
	"testing"

	"github.com/stretchr/testify/require"
)

const meetingMinutes = "# 周会纪要\n\n- [ ] 联系客户\n- [ ] 整理会议记录\n- [ ] 联系客户\n"

func TestParseCheckboxesTwoSameNames(t *testing.T) {
	boxes, err := ParseCheckboxes(meetingMinutes)
	require.NoError(t, err)
	require.Len(t, boxes, 3)

	require.Equal(t, "联系客户", boxes[0].Label)
	require.Equal(t, "联系客户", boxes[2].Label)
	require.Equal(t, boxes[0].ContentHash, boxes[2].ContentHash, "same label means same content version")
	require.Equal(t, 0, boxes[0].SameLabelOrdinal)
	require.Equal(t, 1, boxes[2].SameLabelOrdinal)
	require.Equal(t, []int{1, 0}, boxes[0].Path, "document child 1 is the list, child 0 its first item")
	require.Equal(t, []int{1, 1}, boxes[1].Path)
	require.Equal(t, []int{1, 2}, boxes[2].Path)
	require.False(t, boxes[0].Checked)
}

func TestParseCheckboxesCheckedNestedAndSections(t *testing.T) {
	content := "# 一组\n\n- [x] 联系客户\n\n## 二组\n\n- [ ] 联系客户\n  - [ ] 跟进纪要\n"
	boxes, err := ParseCheckboxes(content)
	require.NoError(t, err)
	require.Len(t, boxes, 3)

	require.True(t, boxes[0].Checked)
	require.Equal(t, []int{1, 0}, boxes[0].Path, "list under the first heading")
	require.Equal(t, 0, boxes[0].SameLabelOrdinal)

	require.False(t, boxes[1].Checked)
	require.Equal(t, []int{3, 0}, boxes[1].Path, "second section list is document child 3")
	require.Equal(t, 1, boxes[1].SameLabelOrdinal, "the second identical label gets ordinal 1")

	require.Equal(t, "跟进纪要", boxes[2].Label)
	require.Equal(t, []int{3, 0, 1, 0}, boxes[2].Path, "nested list item carries the full root path")
}

func TestNormalizeLabelStripsWhitespaceAndEntities(t *testing.T) {
	require.Equal(t, "联系 客户", NormalizeLabel("  联系\t\r\n客户  "))
	require.Equal(t, "A & B", NormalizeLabel("A &amp; B"))
	require.Equal(t, Fingerprint("联系 客户"), Fingerprint(NormalizeLabel("联系\t客户")))
	require.Equal(t, Fingerprint("联系客户"), Fingerprint(NormalizeLabel("联系客户")))
}

func TestResolveBindsEachSameNameItemByStablePath(t *testing.T) {
	boxes, err := ParseCheckboxes(meetingMinutes)
	require.NoError(t, err)

	first := AnchorFromCheckbox(boxes[0])
	second := AnchorFromCheckbox(boxes[2])

	firstResolution := Resolve(first, boxes)
	require.Equal(t, StatusActive, firstResolution.Status)
	require.Equal(t, boxes[0].Path, firstResolution.Target.Path)
	require.Equal(t, 0, firstResolution.Target.SameLabelOrdinal)

	secondResolution := Resolve(second, boxes)
	require.Equal(t, StatusActive, secondResolution.Status)
	require.Equal(t, boxes[2].Path, secondResolution.Target.Path)
	require.Equal(t, 1, secondResolution.Target.SameLabelOrdinal)

	// The two links never resolve to each other's checkbox.
	require.NotEqual(t, PathKey(firstResolution.Target.Path), PathKey(secondResolution.Target.Path))
}

func TestResolveReorderMovingSiblingMakesFirstLinkPending(t *testing.T) {
	// The middle item moves to the front; the two identical labels shift to
	// path [1,1] and [1,2] while the first link's anchored slot [1,0] now
	// holds different content.
	reordered := "# 周会纪要\n\n- [ ] 整理会议记录\n- [ ] 联系客户\n- [ ] 联系客户\n"
	boxes, err := ParseCheckboxes(reordered)
	require.NoError(t, err)
	require.Len(t, boxes, 3)
	require.Equal(t, "整理会议记录", boxes[0].Label)
	require.Equal(t, []int{1, 0}, boxes[0].Path)

	original, err := ParseCheckboxes(meetingMinutes)
	require.NoError(t, err)
	firstLink := AnchorFromCheckbox(original[0])  // path [1,0], label 联系客户 ordinal 0
	secondLink := AnchorFromCheckbox(original[2]) // path [1,2], label 联系客户 ordinal 1

	first := Resolve(firstLink, boxes)
	require.Equal(t, StatusPendingConfirmation, first.Status, "anchored slot changed and the label is duplicated")
	require.Nil(t, first.Target)
	require.Len(t, first.Candidates, 2, "both same-named checkboxes are candidates")
	for _, candidate := range first.Candidates {
		require.Equal(t, "联系客户", candidate.Label)
	}

	second := Resolve(secondLink, boxes)
	require.Equal(t, StatusActive, second.Status, "its stable slot [1,2] still holds the same content version")
	require.Equal(t, []int{1, 2}, second.Target.Path)
	require.Equal(t, 1, second.Target.SameLabelOrdinal)
}

func TestResolveInsertedBlockShiftsAllPathsAndDuplicatesStayPending(t *testing.T) {
	// A paragraph inserted before the list shifts the list from document
	// child 1 to child 3, so neither stored path matches; the duplicated label
	// leaves two content candidates for each link.
	reordered := "# 周会纪要\n\n开场说明。\n\n- [ ] 联系客户\n- [ ] 整理会议记录\n- [ ] 联系客户\n"
	boxes, err := ParseCheckboxes(reordered)
	require.NoError(t, err)
	require.Equal(t, []int{2, 0}, boxes[0].Path, "heading(0), paragraph(1), list(2)")
	require.Equal(t, []int{2, 2}, boxes[2].Path)

	original, err := ParseCheckboxes(meetingMinutes)
	require.NoError(t, err)

	for _, anchor := range []Anchor{AnchorFromCheckbox(original[0]), AnchorFromCheckbox(original[2])} {
		resolution := Resolve(anchor, boxes)
		require.Equal(t, StatusPendingConfirmation, resolution.Status)
		require.Nil(t, resolution.Target, "must not attach to a same-named item by label ordinal guess")
		require.Len(t, resolution.Candidates, 2)
	}
}

func TestResolveUniqueMovedItemRelocatesByContent(t *testing.T) {
	// A uniquely named checkbox moved to another position is still uniquely
	// identified by its content version.
	original := "- [ ] 联系客户\n- [ ] 整理会议记录\n"
	reordered := "- [ ] 整理会议记录\n- [ ] 联系客户\n"
	oldBoxes, err := ParseCheckboxes(original)
	require.NoError(t, err)
	newBoxes, err := ParseCheckboxes(reordered)
	require.NoError(t, err)

	contact := AnchorFromCheckbox(oldBoxes[0])
	resolution := Resolve(contact, newBoxes)
	require.Equal(t, StatusActive, resolution.Status)
	require.Equal(t, "联系客户", resolution.Target.Label)
	require.Equal(t, []int{0, 1}, resolution.Target.Path, "the bare list is document child 0")

	// The other unique item likewise follows its content.
	organize := AnchorFromCheckbox(oldBoxes[1])
	resolution = Resolve(organize, newBoxes)
	require.Equal(t, StatusActive, resolution.Status)
	require.Equal(t, []int{0, 0}, resolution.Target.Path)
}

func TestResolveEditedLabelAtSamePathIsPending(t *testing.T) {
	original := "- [ ] 联系客户\n"
	edited := "- [ ] 联系客户（华东）\n"
	oldBoxes, err := ParseCheckboxes(original)
	require.NoError(t, err)
	newBoxes, err := ParseCheckboxes(edited)
	require.NoError(t, err)

	resolution := Resolve(AnchorFromCheckbox(oldBoxes[0]), newBoxes)
	require.Equal(t, StatusPendingConfirmation, resolution.Status, "content version changed")
	require.Nil(t, resolution.Target)
	require.Empty(t, resolution.Candidates)
}

func TestResolveRemovedCheckboxIsPending(t *testing.T) {
	original := "- [ ] 联系客户\n- [ ] 整理会议记录\n"
	removed := "- [ ] 整理会议记录\n"
	oldBoxes, err := ParseCheckboxes(original)
	require.NoError(t, err)
	newBoxes, err := ParseCheckboxes(removed)
	require.NoError(t, err)

	resolution := Resolve(AnchorFromCheckbox(oldBoxes[0]), newBoxes)
	require.Equal(t, StatusPendingConfirmation, resolution.Status)
	require.Nil(t, resolution.Target)
}

func TestMatchSelectorRejectsWrongHashAndFindsExact(t *testing.T) {
	boxes, err := ParseCheckboxes(meetingMinutes)
	require.NoError(t, err)

	require.Nil(t, MatchSelector(boxes, []int{1, 0}, Fingerprint("别的内容")))
	require.Nil(t, MatchSelector(boxes, []int{9, 9}, boxes[0].ContentHash))

	target := MatchSelector(boxes, boxes[2].Path, boxes[2].ContentHash)
	require.NotNil(t, target)
	require.Equal(t, boxes[2].Label, target.Label)
}

func TestPathKeyRoundTrip(t *testing.T) {
	for _, path := range [][]int{nil, {1, 0}, {3, 0, 1, 0}} {
		key := PathKey(path)
		decoded, err := ParsePathKey(key)
		require.NoError(t, err)
		require.Equal(t, path, decoded)
	}
	_, err := ParsePathKey("1/-2")
	require.Error(t, err)
}

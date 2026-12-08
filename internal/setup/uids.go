package setup

import (
	"sort"

	"github.com/darkodemic/smith/internal/hostfacts"
	"github.com/darkodemic/smith/internal/ops"
)

// IDAllocation is the set of numeric IDs the plan will create. Choosing them
// at plan time makes the plan static and reviewable; useradd is told the
// exact UID and fails loudly if it became taken in the meantime.
type IDAllocation struct {
	Accounts map[string]AccountIDs `json:"accounts"`
	Groups   map[string]int        `json:"groups"`
	SubUID   IDRange               `json:"subuid"`
	SubGID   IDRange               `json:"subgid"`
}

// AccountIDs are the UID and primary GID of one account.
type AccountIDs struct {
	UID int `json:"uid"`
	GID int `json:"gid"`
}

// IDRange is a contiguous ID range.
type IDRange struct {
	Start int `json:"start"`
	Count int `json:"count"`
}

// End returns the last ID of the range.
func (r IDRange) End() int { return r.Start + r.Count - 1 }

// SubIDCount is the size of the subordinate range given to the runtime
// account; 65536 matches the upstream rootless Docker guidance.
const SubIDCount = 65536

// AllocateIDs picks free system UIDs and GIDs for the Smith accounts and a
// subordinate range that does not overlap any existing one. Accounts that
// already exist keep their IDs.
func AllocateIDs(f *hostfacts.Facts, accounts []string, extraGroups []string) (IDAllocation, error) {
	minID, maxID := 500, 999
	if v, ok := f.LoginDefs["SYS_UID_MIN"]; ok {
		minID = v
	}
	if v, ok := f.LoginDefs["SYS_UID_MAX"]; ok {
		maxID = v
	}
	usedUID := map[int]bool{}
	for _, id := range f.UsedUIDs {
		usedUID[id] = true
	}
	usedGID := map[int]bool{}
	for _, id := range f.UsedGIDs {
		usedGID[id] = true
	}
	alloc := IDAllocation{Accounts: map[string]AccountIDs{}, Groups: map[string]int{}}

	// Walk from the top of the system range downwards, the same direction
	// useradd --system uses, and pick IDs that are free as both UID and GID
	// so each account gets a matching user-private group.
	next := maxID
	pick := func() (int, error) {
		for next >= minID {
			id := next
			next--
			if !usedUID[id] && !usedGID[id] {
				usedUID[id], usedGID[id] = true, true
				return id, nil
			}
		}
		return 0, ops.New(ops.CategoryPrecondition, "no free system UID/GID pair left in the configured range").
			WithRemediation("free an ID in the SYS_UID range or adjust /etc/login.defs")
	}
	for _, name := range accounts {
		if acc := f.Account(name); acc.Exists {
			alloc.Accounts[name] = AccountIDs{UID: acc.UID, GID: acc.GID}
			continue
		}
		id, err := pick()
		if err != nil {
			return alloc, err
		}
		// A group of that name without an account is what an interrupted
		// useradd leaves behind; it is reused rather than fought over.
		if gid, ok := f.Groups[name]; ok {
			alloc.Accounts[name] = AccountIDs{UID: id, GID: gid}
			continue
		}
		alloc.Accounts[name] = AccountIDs{UID: id, GID: id}
	}
	for _, g := range extraGroups {
		if gid, ok := f.Groups[g]; ok {
			alloc.Groups[g] = gid
			continue
		}
		id, err := pick()
		if err != nil {
			return alloc, err
		}
		alloc.Groups[g] = id
	}

	// The first account is the runtime account. A range it already owns is
	// reused, or every re-run would append a fresh one to /etc/subuid.
	runtime := ""
	if len(accounts) > 0 {
		runtime = accounts[0]
	}
	alloc.SubUID = existingSubRange(f.SubUID, runtime, func() IDRange { return allocateSubRange(f.SubUID) })
	alloc.SubGID = existingSubRange(f.SubGID, runtime, func() IDRange { return allocateSubRange(f.SubGID) })
	return alloc, nil
}

// existingSubRange returns the range owner already holds, or allocates one.
func existingSubRange(ranges []hostfacts.SubIDRange, owner string, allocate func() IDRange) IDRange {
	for _, r := range ranges {
		if owner != "" && r.Owner == owner {
			return IDRange{Start: r.Start, Count: r.Count}
		}
	}
	return allocate()
}

// allocateSubRange returns the first SubIDCount-sized range at or above
// 100000 that does not overlap an existing range.
func allocateSubRange(existing []hostfacts.SubIDRange) IDRange {
	sorted := append([]hostfacts.SubIDRange{}, existing...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Start < sorted[j].Start })
	start := 100000
	for _, r := range sorted {
		if r.End() < start {
			continue
		}
		if r.Start >= start+SubIDCount {
			break
		}
		start = r.End() + 1
	}
	return IDRange{Start: start, Count: SubIDCount}
}

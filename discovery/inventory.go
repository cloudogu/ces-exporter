package discovery

import (
	"slices"
	"strings"
)

// ClaimsOf returns the claims of one owner, ordered by PVC name.
func (i Inventory) ClaimsOf(owner Owner) []Claim {
	var claims []Claim
	for _, claim := range i.Claims {
		if claim.OwnerType == owner.Type && claim.OwnerName == owner.Name {
			claims = append(claims, claim)
		}
	}
	slices.SortFunc(claims, func(a, b Claim) int {
		return strings.Compare(a.PVCName, b.PVCName)
	})
	return claims
}

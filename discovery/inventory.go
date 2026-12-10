package discovery

// ClaimsOf returns the claims of one owner.
func (i Inventory) ClaimsOf(owner Owner) []Claim {
	var claims []Claim
	for _, claim := range i.Claims {
		if claim.OwnerType == owner.Type && claim.OwnerName == owner.Name {
			claims = append(claims, claim)
		}
	}
	return claims
}

package tools

import appie "github.com/gwillem/appie-go"

// In tool output price is always the regular price and bonus_price the discounted one.

type ahAmount struct {
	Amount float64 `json:"amount"`
}

// ahPrice is the priceV2 of AH's GraphQL API.
type ahPrice struct {
	Now      *ahAmount `json:"now"`
	Was      *ahAmount `json:"was"`
	Discount *struct {
		Description string `json:"description"`
	} `json:"discount"`
}

// prices returns the regular price, and the bonus price if there is one. A nil p has
// neither. AH sometimes sends a discount without was; then both are now.
func (p *ahPrice) prices() (price, bonusPrice float64, isBonus bool, mechanism string) {
	if p == nil {
		return 0, 0, false, ""
	}
	if p.Now != nil {
		price = p.Now.Amount
	}
	if p.Discount == nil {
		return price, 0, false, ""
	}
	bonusPrice = price
	if p.Was != nil && p.Was.Amount > 0 {
		price = p.Was.Amount
	}
	return price, bonusPrice, true, p.Discount.Description
}

// prices returns the regular price, and the bonus price if there is one.
func prices(p appie.Product) (price, bonusPrice float64) {
	if !p.IsBonus {
		return p.Price.Now, 0
	}
	if p.Price.Was == 0 {
		return p.Price.Now, p.Price.Now
	}
	return p.Price.Was, p.Price.Now
}

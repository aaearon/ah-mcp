package tools

import (
	"context"

	appie "github.com/gwillem/appie-go"
)

const bonusGroupQuery = `query FetchBonusPromotionWithProducts($id: String, $periodStart: String, $periodEnd: String) {
  bonusPromotions(
    input: {
      id: $id
      periodStart: $periodStart
      periodEnd: $periodEnd
      filterUnavailableProducts: true
      forcePromotionVisibility: true
      showAllPromotionSegments: true
    }
  ) {
    products {
      id
      title
      salesUnitSize
      priceV2(
        periodStart: $periodStart
        periodEnd: $periodEnd
        filterUnavailableProducts: true
        forcePromotionVisibility: true
      ) {
        now { amount }
        was { amount }
        promotionLabel { tiers { description } }
      }
      imagePack { large { url } }
    }
  }
}`

// getBonusGroupProducts fetches the products of a bonus group in a given period.
// appie-go has this for the current period only, where a group of next week is
// empty or has other prices.
func getBonusGroupProducts(ctx context.Context, c *appie.Client, segmentID string, period appie.BonusPeriod) ([]appie.Product, error) {
	var resp struct {
		BonusPromotions []struct {
			Products []struct {
				ID            int    `json:"id"`
				Title         string `json:"title"`
				SalesUnitSize string `json:"salesUnitSize"`
				PriceV2       struct {
					Now, Was struct {
						Amount float64 `json:"amount"`
					}
					PromotionLabel struct {
						Tiers []struct {
							Description string `json:"description"`
						} `json:"tiers"`
					} `json:"promotionLabel"`
				} `json:"priceV2"`
				ImagePack []struct {
					Large struct {
						URL string `json:"url"`
					} `json:"large"`
				} `json:"imagePack"`
			} `json:"products"`
		} `json:"bonusPromotions"`
	}
	vars := map[string]any{"id": segmentID, "periodStart": period.StartDate, "periodEnd": period.EndDate}
	if err := c.DoGraphQL(ctx, bonusGroupQuery, vars, &resp); err != nil {
		return nil, err
	}
	var products []appie.Product
	for _, promotion := range resp.BonusPromotions {
		for _, p := range promotion.Products {
			product := appie.Product{
				ID: p.ID, Title: p.Title, UnitSize: p.SalesUnitSize, IsBonus: true,
				Price: appie.Price{Now: p.PriceV2.Now.Amount, Was: p.PriceV2.Was.Amount},
			}
			if tiers := p.PriceV2.PromotionLabel.Tiers; len(tiers) > 0 {
				product.BonusMechanism = tiers[0].Description
			}
			if len(p.ImagePack) > 0 {
				product.Images = []appie.Image{{URL: p.ImagePack[0].Large.URL}}
			}
			products = append(products, product)
		}
	}
	return products, nil
}

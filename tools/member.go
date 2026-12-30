package tools

import (
	"context"
	"fmt"

	appie "github.com/gwillem/appie-go"
	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
)

// RegisterMemberTools registers member profile MCP tools.
func RegisterMemberTools(s *server.MCPServer, deps Deps) {
	tool := mcp.NewTool("ah_get_member_profile",
		readTool,
		mcp.WithTitleAnnotation("Albert Heijn: Member Profile"),
		mcp.WithDescription(
			"Get your Albert Heijn member profile. "+
				"Returns name, email, member_since, and bonus_card_number (last 4 digits only).",
		),
	)
	addTool(s, deps, tool, func(ctx context.Context, req mcp.CallToolRequest, c *appie.Client) (*mcp.CallToolResult, error) {
		member, err := c.GetMember(ctx)
		if err != nil {
			return errResult(fmt.Sprintf("Failed to get member profile: %v", err)), nil
		}

		// Mask bonus card: show only last 4 digits.
		bonusCard := member.BonusCardNumber
		if len(bonusCard) > 4 {
			bonusCard = "****" + bonusCard[len(bonusCard)-4:]
		}

		type profile struct {
			Name            string `json:"name"`
			Email           string `json:"email"`
			BonusCardNumber string `json:"bonus_card_number,omitempty"`
			DateOfBirth     string `json:"date_of_birth,omitempty"`
		}
		return jsonResult(profile{
			Name:            member.FirstName + " " + member.LastName,
			Email:           member.Email,
			BonusCardNumber: bonusCard,
			DateOfBirth:     member.DateOfBirth,
		})
	})
}

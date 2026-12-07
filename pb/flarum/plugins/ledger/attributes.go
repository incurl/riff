package ledger

import (
	"context"

	"github.com/incurl/riff/pb/flarum/api"
	"github.com/incurl/riff/pb/flarum/plugin"
)

// The attributes the frontend reads.
//
// They are the frontend data-interface adaptation layer: the SPA reads a
// member's points and level off the USER resource and the shop's prices off
// the FORUM document, so a page renders the economy without a second
// request per member.
//
// **THE READS ARE MEMOIZED PER REQUEST.** An attribute is computed for
// EVERY resource of a type on a page, so a listing of twenty posts renders
// twenty authors — and twenty separate ledger reads would be twenty
// aggregate queries over the transaction table. The request cache turns
// that into one read per account, which is the difference between a
// listing that costs a query per row and a listing that costs a handful.

// declareAttributes declares the plugin's attribute contributions.
func (p *Plugin) declareAttributes(ext *plugin.Extenders) {
	// The member's balance, on the user resource.
	//
	// It is visible to EVERYBODY: a member's points are public reputation,
	// like the gamification plugin's score. The FROZEN amount is not — it
	// would expose a redemption in progress — so only the balance is
	// published.
	ext.AddAttribute(plugin.AttributeContributor{
		Resource: api.TypeUser,
		Name:     "ledgerPoints",
		Value:    p.userPoints,
	})

	// The member's level, on the user resource.
	ext.AddAttribute(plugin.AttributeContributor{
		Resource: api.TypeUser,
		Name:     "ledgerLevel",
		Value:    p.userLevel,
	})

	// The member's level NAME, which a badge next to the name renders.
	ext.AddAttribute(plugin.AttributeContributor{
		Resource: api.TypeUser,
		Name:     "ledgerLevelName",
		Value: func(ctx context.Context, req *plugin.AttributeRequest) (any, error) {
			progress, err := p.levelProgressFor(ctx, req)
			if err != nil {
				return nil, err
			}

			return progress.Current.Name, nil
		},
	})

	// The member's level COLOUR, for the badge.
	ext.AddAttribute(plugin.AttributeContributor{
		Resource: api.TypeUser,
		Name:     "ledgerLevelColor",
		Value: func(ctx context.Context, req *plugin.AttributeRequest) (any, error) {
			progress, err := p.levelProgressFor(ctx, req)
			if err != nil {
				return nil, err
			}

			return progress.Current.Color, nil
		},
	})

	// The shop's prices, on the forum document. They are instance-wide, so
	// they belong on the forum rather than on every user.
	ext.AddAttribute(plugin.AttributeContributor{
		Resource: api.TypeForum,
		Name:     "riff-ledger.privilegeCosts",
		Value: func(_ context.Context, req *plugin.AttributeRequest) (any, error) {
			costs, err := PrivilegeCosts(req.App)
			if err != nil {
				return nil, err
			}

			out := make([]map[string]any, 0, len(costs))
			for _, cost := range costs {
				out = append(out, map[string]any{
					"privilege": cost.Privilege,
					"cost":      cost.Amount,
					"days":      cost.Days,
					"enabled":   cost.Enabled,
				})
			}

			return out, nil
		},
	})

	// Whether the ledger is running at all, so the SPA can hide the shop
	// rather than render a page whose every control answers 503.
	ext.AddAttribute(plugin.AttributeContributor{
		Resource: api.TypeForum,
		Name:     "riff-ledger.enabled",
		Value: func(context.Context, *plugin.AttributeRequest) (any, error) {
			return true, nil
		},
	})

	// Whether the CALLER may administer the ledger, so the SPA offers the
	// admin controls exactly when the routes would accept them.
	ext.AddAttribute(plugin.AttributeContributor{
		Resource: api.TypeForum,
		Name:     "riff-ledger.canAdminister",
		Value: func(_ context.Context, req *plugin.AttributeRequest) (any, error) {
			return req.IsAdmin, nil
		},
	})
}

// userPoints returns a member's balance.
//
// It is memoized per request, keyed by the account, so a page of twenty
// authors costs one read per DISTINCT author rather than one per row.
func (p *Plugin) userPoints(ctx context.Context, req *plugin.AttributeRequest) (any, error) {
	if req.RecordID == "" {
		return int64(0), nil
	}

	value, err := plugin.RequestCacheFrom(ctx).Get("ledger.points:"+req.RecordID, func() (any, error) {
		summary, err := p.engine.Summary(req.App, req.RecordID)
		if err != nil {
			return nil, err
		}

		return summary.Balance, nil
	})
	if err != nil {
		return nil, err
	}

	points, ok := value.(int64)
	if !ok {
		return int64(0), nil
	}

	return points, nil
}

// userLevel returns a member's level number.
func (p *Plugin) userLevel(ctx context.Context, req *plugin.AttributeRequest) (any, error) {
	progress, err := p.levelProgressFor(ctx, req)
	if err != nil {
		return nil, err
	}

	return progress.Current.Number, nil
}

// levelProgressFor returns a member's level progress, memoized per request.
//
// The three level attributes (number, name, colour) are ONE question asked
// three times, and the answer needs the member's lifetime points — which is
// an aggregate over the transaction table. Without the memoization a page
// of twenty authors would sum twenty histories three times each.
func (p *Plugin) levelProgressFor(ctx context.Context, req *plugin.AttributeRequest) (LevelProgress, error) {
	if req.RecordID == "" {
		return LevelProgress{}, nil
	}

	value, err := plugin.RequestCacheFrom(ctx).Get("ledger.level:"+req.RecordID, func() (any, error) {
		progress, _, err := p.engine.MemberLevel(req.App, req.RecordID)
		if err != nil {
			return nil, err
		}

		return progress, nil
	})
	if err != nil {
		return LevelProgress{}, err
	}

	progress, ok := value.(LevelProgress)
	if !ok {
		return LevelProgress{}, nil
	}

	return progress, nil
}

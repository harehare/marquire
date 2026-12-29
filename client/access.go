package client

import "context"

// What a member of an organization may do with a database. Owners and admins may change every one.
const (
	AccessNone  = "none"
	AccessRead  = "read"
	AccessWrite = "write"
)

// DatabaseAccess is what one member may do with a database. Own says that it was given to them on
// this database, rather than being the organization's default or that of an owner or admin.
type DatabaseAccess struct {
	UserID string `json:"user_id"`
	Email  string `json:"email"`
	Role   string `json:"role"`
	Access string `json:"access"`
	Own    bool   `json:"own"`
}

// ListDatabaseAccess says what each member may do with a database. It needs org:admin, as setting it does.
func (c *Client) ListDatabaseAccess(ctx context.Context, databaseID string) ([]DatabaseAccess, error) {
	var page struct {
		Items []DatabaseAccess `json:"items"`
	}
	_, err := c.do(ctx, "GET", "/v1/databases/"+databaseID+"/access", nil, nil, &page)

	return page.Items, err
}

// SetDatabaseAccess gives a member an access of their own to a database, before the organization's
// default. Branches follow the database they were made from.
func (c *Client) SetDatabaseAccess(ctx context.Context, databaseID, userID, access string) (DatabaseAccess, error) {
	var a DatabaseAccess
	_, err := c.do(ctx, "PUT", "/v1/databases/"+databaseID+"/access/"+userID, map[string]string{"access": access}, nil, &a)

	return a, err
}

// ResetDatabaseAccess takes it back, which leaves the member the organization's default.
func (c *Client) ResetDatabaseAccess(ctx context.Context, databaseID, userID string) error {
	_, err := c.do(ctx, "DELETE", "/v1/databases/"+databaseID+"/access/"+userID, nil, nil, nil)
	return err
}

// SetMemberAccess sets the organization's default: what members may do with databases on which
// they have no access of their own, later ones among them.
func (c *Client) SetMemberAccess(ctx context.Context, orgID, access string) error {
	_, err := c.do(ctx, "PUT", "/v1/orgs/"+orgID+"/member-access", map[string]string{"access": access}, nil, nil)
	return err
}

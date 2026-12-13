package store

import "context"

// StorageUsed is what an organization keeps on disk: each database's last measured store and
// every backup. A database that was never measured counts as empty.
func StorageUsed(ctx context.Context, s Store, orgID string) (int64, error) {
	instances, err := s.ListOrgInstances(ctx, orgID)
	if err != nil {
		return 0, err
	}

	backups, err := s.ListOrgBackups(ctx, orgID)
	if err != nil {
		return 0, err
	}
	var n int64

	for _, in := range instances {
		if in.StoreBytes != nil {
			n += *in.StoreBytes
		}
	}

	for _, b := range backups {
		n += b.Bytes
	}

	return n, nil
}

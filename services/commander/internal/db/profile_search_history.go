package db

import (
	"context"
	"time"
)

func (c *cacheDB) WasProfileSearched(ctx context.Context, platform, identifier string) (bool, error) {
	count, err := c.client.Exists(ctx, "profile-search:"+platform+":"+identifier).Result()
	return count != 0, err
}

func (c *cacheDB) RememberProfileSearch(ctx context.Context, platform, identifier string, ttl time.Duration) error {
	return c.client.Set(ctx, "profile-search:"+platform+":"+identifier, "1", ttl).Err()
}

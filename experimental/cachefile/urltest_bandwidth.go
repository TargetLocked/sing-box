package cachefile

import (
	"bytes"

	"github.com/sagernet/bbolt"
)

var bucketURLTestBandwidth = []byte("urltest_bandwidth")

// LoadURLTestBandwidth returns the bandwidth records of a URLTest group, or nil if there are none.
func (c *CacheFile) LoadURLTestBandwidth(group string) []byte {
	var records []byte
	c.view(func(t *bbolt.Tx) error {
		bucket := c.bucket(t, bucketURLTestBandwidth)
		if bucket != nil {
			records = bytes.Clone(bucket.Get([]byte(group)))
		}
		return nil
	})
	return records
}

func (c *CacheFile) StoreURLTestBandwidth(group string, records []byte) error {
	return c.batch(func(t *bbolt.Tx) error {
		bucket, err := c.createBucket(t, bucketURLTestBandwidth)
		if err != nil {
			return err
		}
		return bucket.Put([]byte(group), records)
	})
}

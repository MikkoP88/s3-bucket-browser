package api

import (
	"github.com/MikkoP88/s3-bucket-browser/internal/apitest"
	"github.com/MikkoP88/s3-bucket-browser/pkg/core/profile"
)

// The hermetic S3 endpoint lives in internal/apitest (the terminal face's
// tests seat through the same fake); these aliases keep the api test
// corpus on its historical names.
type fakeS3 = apitest.FakeS3

func newFakeS3(buckets ...string) *fakeS3 { return apitest.NewFakeS3(buckets...) }

func fakeS3Source(name, url string) profile.Source { return apitest.S3Source(name, url) }

func splitS3Path(p string) (bucket, key string) { return apitest.SplitS3Path(p) }

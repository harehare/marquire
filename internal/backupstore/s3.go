package backupstore

import (
	"context"
	"errors"
	"io"
	"net/url"
	"strings"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
)

// s3 is a bucket of AWS S3 or anything that speaks its API (R2, MinIO, GCS in interoperability
// mode). The URL is s3://bucket/prefix?endpoint=https://host&region=name; credentials come from
// the usual environment variables, the AWS credentials file, or the instance's role.
type s3 struct {
	c              *minio.Client
	bucket, prefix string
}

func openS3(u *url.URL) (Store, error) {
	if u.Host == "" {
		return nil, errors.New("s3: needs a bucket, as in s3://my-bucket/marquire")
	}
	q := u.Query()
	endpoint, secure := "s3.amazonaws.com", true

	if e := q.Get("endpoint"); e != "" {
		eu, err := url.Parse(e)
		if err != nil || eu.Host == "" || (eu.Scheme != "https" && eu.Scheme != "http") {
			return nil, errors.New("s3: endpoint must be an http or https address")
		}
		endpoint, secure = eu.Host, eu.Scheme == "https"
	}

	c, err := minio.New(endpoint, &minio.Options{
		Creds: credentials.NewChainCredentials([]credentials.Provider{
			&credentials.EnvAWS{}, &credentials.FileAWSCredentials{}, &credentials.IAM{},
		}),
		Secure: secure, Region: q.Get("region"),
	})
	if err != nil {
		return nil, err
	}

	prefix := strings.Trim(u.Path, "/")
	if prefix != "" {
		prefix += "/"
	}

	return &s3{c: c, bucket: u.Host, prefix: prefix}, nil
}

func (s *s3) Put(ctx context.Context, key string, r io.Reader, size int64) error {
	// An unsigned payload is what every S3-compatible service accepts; TLS protects it.
	_, err := s.c.PutObject(ctx, s.bucket, s.prefix+key, io.LimitReader(r, size), size,
		minio.PutObjectOptions{DisableContentSha256: true})

	return err
}

func (s *s3) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	o, err := s.c.GetObject(ctx, s.bucket, s.prefix+key, minio.GetObjectOptions{})
	if err != nil {
		return nil, err
	}

	if _, err := o.Stat(); err != nil { // the request is only sent on first use
		o.Close()

		if minio.ToErrorResponse(err).Code == "NoSuchKey" {
			return nil, ErrNotFound
		}

		return nil, err
	}

	return o, nil
}

func (s *s3) List(ctx context.Context, prefix string) ([]string, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var out []string

	for o := range s.c.ListObjects(ctx, s.bucket, minio.ListObjectsOptions{Prefix: s.prefix + prefix, Recursive: true}) {
		if o.Err != nil {
			return nil, o.Err
		}
		out = append(out, strings.TrimPrefix(o.Key, s.prefix))
	}

	return out, nil
}

func (s *s3) Delete(ctx context.Context, key string) error {
	return s.c.RemoveObject(ctx, s.bucket, s.prefix+key, minio.RemoveObjectOptions{})
}

func init() { Register("s3", openS3) }

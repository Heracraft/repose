package connproxy

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/heracraft/repose/internal/connectors"
)

// dropSigV4Header reports whether h is a SigV4 header the guest's SDK
// added with placeholder keys, which the proxy strips before re-signing.
func dropSigV4Header(h string) bool {
	switch h {
	case "X-Amz-Date", "X-Amz-Security-Token", "X-Amz-Content-Sha256",
		"X-Amz-Credential", "X-Amz-Signature", "X-Amz-Signedheaders":
		return true
	}
	return false
}

// signSigV4 signs req in place with AWS Signature Version 4 using creds
// for region and service at now. body is the exact request body bytes.
func signSigV4(req *http.Request, body []byte, creds *connectors.SigV4Spec, region, service string, now time.Time) {
	t := now.UTC()
	amzDate := t.Format("20060102T150405Z")
	dateStamp := t.Format("20060102")

	sum := sha256.Sum256(body)
	payloadHash := hex.EncodeToString(sum[:])

	req.Header.Del("Authorization")
	req.Header.Set("X-Amz-Date", amzDate)
	req.Header.Set("X-Amz-Content-Sha256", payloadHash)
	if creds.SessionToken != "" {
		req.Header.Set("X-Amz-Security-Token", creds.SessionToken)
	} else {
		req.Header.Del("X-Amz-Security-Token")
	}

	host := req.Host
	if host == "" {
		host = req.URL.Host
	}

	canonicalURI := sigV4CanonicalURI(req.URL, service)
	canonicalQuery := sigV4CanonicalQuery(req.URL.RawQuery)
	canonicalHeaders, signedHeaders := sigV4CanonicalHeaders(host, req.Header)

	canonicalRequest := strings.Join([]string{
		req.Method,
		canonicalURI,
		canonicalQuery,
		canonicalHeaders,
		signedHeaders,
		payloadHash,
	}, "\n")

	crSum := sha256.Sum256([]byte(canonicalRequest))
	scope := dateStamp + "/" + region + "/" + service + "/aws4_request"
	stringToSign := "AWS4-HMAC-SHA256\n" + amzDate + "\n" + scope + "\n" + hex.EncodeToString(crSum[:])

	kDate := hmacSHA256([]byte("AWS4"+creds.SecretAccessKey), dateStamp)
	kRegion := hmacSHA256(kDate, region)
	kService := hmacSHA256(kRegion, service)
	kSigning := hmacSHA256(kService, "aws4_request")
	sig := hex.EncodeToString(hmacSHA256(kSigning, stringToSign))

	req.Header.Set("Authorization", "AWS4-HMAC-SHA256 Credential="+creds.AccessKeyID+"/"+scope+", SignedHeaders="+signedHeaders+", Signature="+sig)
}

func sigV4CanonicalURI(u *url.URL, service string) string {
	esc := u.EscapedPath()
	if esc == "" {
		return "/"
	}
	if !strings.HasPrefix(esc, "/") {
		esc = "/" + esc
	}
	segs := strings.Split(esc, "/")
	for i, seg := range segs {
		if seg == "" {
			continue
		}
		// Decode once so we normalize percent-encoding to RFC 3986 uppercase.
		dec, err := url.PathUnescape(seg)
		if err != nil {
			dec = seg
		}
		once := awsURIEncode(dec)
		if service == "s3" {
			segs[i] = once
		} else {
			segs[i] = awsURIEncode(once)
		}
	}
	return strings.Join(segs, "/")
}

func sigV4CanonicalQuery(rawQuery string) string {
	if rawQuery == "" {
		return ""
	}
	type kv struct{ k, v string }
	var pairs []kv
	for _, part := range strings.Split(rawQuery, "&") {
		if part == "" {
			continue
		}
		k, v, _ := strings.Cut(part, "=")
		dk, err := url.QueryUnescape(k)
		if err != nil {
			dk = k
		}
		dv, err := url.QueryUnescape(v)
		if err != nil {
			dv = v
		}
		pairs = append(pairs, kv{k: awsURIEncode(dk), v: awsURIEncode(dv)})
	}
	sort.Slice(pairs, func(i, j int) bool {
		if pairs[i].k != pairs[j].k {
			return pairs[i].k < pairs[j].k
		}
		return pairs[i].v < pairs[j].v
	})
	var b strings.Builder
	for i, p := range pairs {
		if i > 0 {
			b.WriteByte('&')
		}
		b.WriteString(p.k)
		b.WriteByte('=')
		b.WriteString(p.v)
	}
	return b.String()
}

func sigV4CanonicalHeaders(host string, hdr http.Header) (canonical, signed string) {
	m := map[string][]string{
		"host": {trimSpaces(host)},
	}
	for k, vs := range hdr {
		lk := strings.ToLower(k)
		if lk == "host" || lk == "authorization" {
			continue
		}
		if lk == "content-type" || strings.HasPrefix(lk, "x-amz-") {
			for _, v := range vs {
				m[lk] = append(m[lk], trimSpaces(v))
			}
		}
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var cb strings.Builder
	for _, k := range keys {
		cb.WriteString(k)
		cb.WriteByte(':')
		cb.WriteString(strings.Join(m[k], ","))
		cb.WriteByte('\n')
	}
	return cb.String(), strings.Join(keys, ";")
}

// awsURIEncode encodes s per AWS SigV4 RFC 3986 (unreserved: A-Z a-z 0-9 - _ . ~).
func awsURIEncode(s string) string {
	const hexDigits = "0123456789ABCDEF"
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') ||
			c == '-' || c == '_' || c == '.' || c == '~' {
			b.WriteByte(c)
		} else {
			b.WriteByte('%')
			b.WriteByte(hexDigits[c>>4])
			b.WriteByte(hexDigits[c&0x0f])
		}
	}
	return b.String()
}

func trimSpaces(s string) string {
	fields := strings.Fields(s)
	return strings.Join(fields, " ")
}

func hmacSHA256(key []byte, msg string) []byte {
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte(msg))
	return mac.Sum(nil)
}

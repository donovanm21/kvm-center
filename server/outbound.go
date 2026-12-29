package main

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"time"
)

// deliveryClient posts to addresses that an operator configured: webhooks,
// audit shipping, metrics. Go's default client follows a 301, 302 or 303 with
// a GET that has no body, and a 200 to that looks like a delivery. Only
// redirects that repeat the request (307, 308) are followed.
var deliveryClient = &http.Client{
	Timeout: 10 * time.Second,
	CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if req.Method != via[0].Method {
			return fmt.Errorf("redirected to %s://%s, which drops the content: enter the final address", req.URL.Scheme, req.URL.Host)
		}
		if len(via) >= 10 {
			return errors.New("too many redirects")
		}
		return nil
	},
}

// deliver sends req. Errors name the host only: the rest of a webhook's
// address is often its secret, and errors end up in the audit log.
func deliver(req *http.Request) error {
	resp, err := deliveryClient.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return fmt.Errorf("%s: %w", req.URL.Host, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return &replyError{req.URL.Host, resp.StatusCode}
	}
	return nil
}

// replyError is an answer other than success.
type replyError struct {
	host string
	code int
}

func (e *replyError) Error() string { return fmt.Sprintf("%s replied %d", e.host, e.code) }

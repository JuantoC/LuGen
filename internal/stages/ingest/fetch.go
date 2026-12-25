package ingest

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	userAgent = "LuGen"

	maxAttempts    = 3
	attemptTimeout = 30 * time.Second
	firstRetryWait = time.Second
	retryWaitRatio = 2

	maxPageBytes = 10 * 1024 * 1024

	pageParameter = "paged"
)

var (
	errInvalidFeedURL  = errors.New("invalid feed URL")
	errInvalidResponse = errors.New("source sent an invalid HTTP or TLS response")
)

type statusError int

func (s statusError) Error() string {
	return fmt.Sprintf("source answered status %d", int(s))
}

func pageURL(feed *url.URL, number int) string {
	if number == 1 {
		return feed.String()
	}
	isPage := func(name string) bool { return name == pageParameter }
	parameters := append(parametersWithout(feed.RawQuery, isPage), fmt.Sprintf("%s=%d", pageParameter, number))
	page := *feed
	page.RawQuery = strings.Join(parameters, "&")
	return page.String()
}

func fetch(ctx context.Context, client *http.Client, pageURL string) ([]byte, error) {
	body, err := attemptFetch(ctx, client, pageURL)
	wait := firstRetryWait
	for attempt := 2; attempt <= maxAttempts && isTransient(err); attempt++ {
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("%w before retrying after: %w", ctx.Err(), err)
		case <-time.After(wait):
		}
		wait *= retryWaitRatio
		body, err = attemptFetch(ctx, client, pageURL)
	}
	return body, err
}

func isTransient(err error) bool {
	if status, ok := errors.AsType[statusError](err); ok {
		return status >= http.StatusInternalServerError
	}
	return err != nil && !errors.Is(err, ErrPageTooLarge) && !errors.Is(err, errInvalidFeedURL)
}

func attemptFetch(ctx context.Context, client *http.Client, pageURL string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, attemptTimeout)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, pageURL, http.NoBody)
	if err != nil {
		return nil, errInvalidFeedURL
	}
	request.Header.Set("User-Agent", userAgent)
	// On a reused connection, net/http repeats a failed GET by itself, beyond maxAttempts.
	request.Close = true
	response, err := client.Do(request)
	if err != nil {
		return nil, safeCause(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, statusError(response.StatusCode)
	}
	return readPageBody(response.Body)
}

func readPageBody(body io.Reader) ([]byte, error) {
	content, err := io.ReadAll(io.LimitReader(body, maxPageBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read the feed: %w", safeCause(err))
	}
	if len(content) > maxPageBytes {
		return nil, ErrPageTooLarge
	}
	return content, nil
}

// safeCause lets only known causes through: the rest quote the URL or what the source sent, which can have credentials.
func safeCause(err error) error {
	for _, known := range []error{context.Canceled, context.DeadlineExceeded, io.ErrUnexpectedEOF, io.EOF} {
		if errors.Is(err, known) {
			return known
		}
	}
	if network, ok := errors.AsType[*net.OpError](err); ok {
		return network
	}
	return errInvalidResponse
}

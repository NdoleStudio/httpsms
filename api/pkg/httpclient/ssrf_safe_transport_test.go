package httpclient

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSSRFSafeTransportDoesNotConnectToPrivateServer(t *testing.T) {
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { requests++ }))
	defer server.Close()
	client := &http.Client{Transport: NewSSRFSafeTransport()}

	for _, url := range []string{server.URL, strings.Replace(server.URL, "127.0.0.1", "localhost", 1)} {
		response, err := client.Get(url)
		if err == nil {
			_ = response.Body.Close()
		}

		require.ErrorIs(t, err, ErrNonPublicAddress, url)
	}
	assert.Zero(t, requests)
}

func TestRejectNonPublicAddress(t *testing.T) {
	for _, address := range []string{
		"0.0.0.0:80",
		"10.0.0.5:80",
		"100.64.0.1:80",
		"127.0.0.1:80",
		"169.254.169.254:80",
		"172.16.0.1:80",
		"192.168.1.1:80",
		"198.18.0.1:80",
		"224.0.0.1:80",
		"255.255.255.255:80",
		"[::]:80",
		"[::1]:80",
		"[::ffff:127.0.0.1]:80",
		"[64:ff9b::a9fe:a9fe]:80",
		"[2002:7f00:1::]:80",
		"[fd00:ec2::254]:80",
		"[fe80::1%eth0]:80",
		"[ff02::1]:80",
		"not-an-ip:80",
	} {
		assert.Error(t, rejectNonPublicAddress("tcp", address, nil), address)
	}

	for _, address := range []string{
		"1.1.1.1:443",
		"100.63.255.255:443",
		"172.32.0.1:443",
		"[::ffff:1.1.1.1]:443",
		"[2606:4700:4700::1111]:443",
	} {
		assert.NoError(t, rejectNonPublicAddress("tcp", address, nil), address)
	}
}

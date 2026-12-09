package main

import (
	"net"
	"net/http"
	"os"
	"strings"
	"time"
)

// healthcheck queries /healthz of the running instance (used by the Docker
// HEALTHCHECK, since the image contains no shell or curl).
func healthcheck() int {
	listen := os.Getenv("LISTEN")
	if listen == "" {
		listen = ":8090"
	}
	host, port, err := net.SplitHostPort(listen)
	if err != nil {
		return 1
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	client := &http.Client{Timeout: 3 * time.Second, Transport: &http.Transport{Proxy: nil}}
	resp, err := client.Get("http://" + host + ":" + port + "/healthz")
	if err != nil {
		return 1
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 1
	}
	return 0
}

package main

import (
	"context"
	"errors"
	"net"
	"net/http"
)

func inferenceBodyError(w http.ResponseWriter, err error) {
	var timeout net.Error
	var tooLarge *http.MaxBytesError
	switch {
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &timeout) && timeout.Timeout():
		fail(w, 408, "request body read deadline exceeded; Core was not called")
	case errors.As(err, &tooLarge):
		fail(w, 413, "inference body exceeds 4 MiB")
	default:
		fail(w, 400, "invalid inference JSON")
	}
}

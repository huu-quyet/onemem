package httpserver

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
)

// decodeBody reads the JSON body into dst. It writes the error response itself,
// so callers only branch on the result.
func (s *Server) decodeBody(w http.ResponseWriter, r *http.Request, dst any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, s.cfg.MaxBodyBytes))
	dec.DisallowUnknownFields()
	err := dec.Decode(dst)
	if err == nil {
		return true
	}
	writeBodyError(w, r, err)
	return false
}

func writeBodyError(w http.ResponseWriter, r *http.Request, err error) {
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		writeError(w, r, http.StatusRequestEntityTooLarge, "payload_too_large", "request body exceeds limit")
		return
	}
	writeError(w, r, http.StatusBadRequest, "invalid_request", bodyProblem(err))
}

// bodyProblem says what is wrong with a body in the caller's terms. An unknown
// field is well-formed JSON, and calling it invalid sends the caller to the wrong
// place.
func bodyProblem(err error) string {
	var wrongType *json.UnmarshalTypeError
	switch {
	case errors.As(err, &wrongType) && wrongType.Field != "":
		return fmt.Sprintf("field %q cannot hold a JSON %s", wrongType.Field, wrongType.Value)
	case errors.Is(err, io.EOF):
		return "request body is empty"
	}
	if name, ok := strings.CutPrefix(err.Error(), "json: unknown field "); ok {
		return "unknown field " + name
	}
	return "request body is not valid JSON"
}

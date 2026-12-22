// Package onemem is the Go client for a OneMem server.
//
// [Client] talks to a running hub over HTTP and needs only a base URL and an API
// token. It is context-aware and reports hub errors as [*APIError], which carries
// the machine-readable code the server returned (for example "seq_conflict" or
// "insufficient_scope").
//
//	c, err := onemem.NewClient("http://127.0.0.1:8080", os.Getenv("ONEMEM_TOKEN"))
//	if err != nil {
//		return err
//	}
//	defer c.Close()
//
//	rec, err := c.Recall(ctx, onemem.RecallRequest{Query: "deploy policy"})
package onemem

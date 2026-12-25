package main

import (
	"strings"
	"testing"
)

func TestGenerate(t *testing.T) {
	got, err := generate([]byte(`
components:
  schemas:
    Item:
      type: object
      description: One item.
      required: [id, kind]
      properties:
        id: {type: string}
        kind: {type: string, enum: [fact, event]}
        version: {type: integer, const: 1}
        seq: {type: [integer, "null"]}
        x-meta: {type: object, additionalProperties: true}
        kinds: {type: array, items: {type: string, enum: [a, b]}}
        nested: {type: object, properties: {of: {$ref: "#/components/schemas/Item"}}}
        any: {}
    SCIMUser: {type: object}
`))
	if err != nil {
		t.Fatal(err)
	}
	want := `
/** One item. */
export type Item = {
  id: string;
  kind: "fact" | "event";
  version?: 1;
  seq?: number | null;
  "x-meta"?: Record<string, unknown>;
  kinds?: ("a" | "b")[];
  nested?: {
    of?: Item;
  };
  any?: unknown;
};
`
	if !strings.HasSuffix(got, want) {
		t.Fatalf("generated:\n%s\nwant suffix:\n%s", got, want)
	}
}

func TestGenerateRefusesAnUnknownType(t *testing.T) {
	_, err := generate([]byte("components: {schemas: {X: {type: date}}}"))
	if err == nil || !strings.Contains(err.Error(), "X: line 1") {
		t.Fatalf("error %v, want one that names the schema and line", err)
	}
}

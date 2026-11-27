package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"

	"gopkg.in/yaml.v3"
)

// decodeStrictYAML decodes a single YAML document into dst while enforcing:
//   - exactly one non-empty YAML mapping document
//   - no duplicate keys anywhere in the document
//   - no unknown fields (yaml.Decoder KnownFields)
//
// It returns the root mapping yaml.Node so callers can distinguish omitted
// fields from explicit null/empty values.
func decodeStrictYAML(data []byte, dst any) (*yaml.Node, error) {
	dec := yaml.NewDecoder(bytes.NewReader(data))
	var doc yaml.Node
	if err := dec.Decode(&doc); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, errors.New("YAML document is empty")
		}
		return nil, fmt.Errorf("parse YAML: %w", err)
	}

	var extra yaml.Node
	if err := dec.Decode(&extra); err != io.EOF {
		if err == nil {
			return nil, errors.New("multiple YAML documents are not allowed")
		}
		return nil, fmt.Errorf("parse trailing YAML content: %w", err)
	}

	if doc.Kind != yaml.DocumentNode || len(doc.Content) != 1 {
		return nil, errors.New("YAML root must be a single document")
	}
	root := doc.Content[0]
	if root.Kind != yaml.MappingNode {
		return nil, errors.New("YAML root must be a mapping")
	}
	if err := checkDuplicateKeys(root); err != nil {
		return nil, err
	}

	strictDec := yaml.NewDecoder(bytes.NewReader(data))
	strictDec.KnownFields(true)
	if err := strictDec.Decode(dst); err != nil {
		return nil, fmt.Errorf("decode YAML schema: %w", err)
	}

	return root, nil
}

// checkDuplicateKeys recursively verifies that no mapping node defines the same key twice.
func checkDuplicateKeys(node *yaml.Node) error {
	if node == nil {
		return nil
	}
	switch node.Kind {
	case yaml.DocumentNode, yaml.SequenceNode:
		for _, child := range node.Content {
			if err := checkDuplicateKeys(child); err != nil {
				return err
			}
		}
	case yaml.MappingNode:
		seen := make(map[string]int, len(node.Content)/2)
		for i := 0; i+1 < len(node.Content); i += 2 {
			k := node.Content[i]
			v := node.Content[i+1]
			if k.Kind != yaml.ScalarNode {
				return fmt.Errorf("line %d: non-scalar YAML mapping keys are not supported", k.Line)
			}
			if prevLine, dup := seen[k.Value]; dup {
				return fmt.Errorf("line %d: duplicate YAML key %q (first defined at line %d)", k.Line, k.Value, prevLine)
			}
			seen[k.Value] = k.Line
			if err := checkDuplicateKeys(v); err != nil {
				return err
			}
		}
	}
	return nil
}

// lookupYAMLKey walks a mapping node along keys and returns the value node if present.
func lookupYAMLKey(root *yaml.Node, keys ...string) (*yaml.Node, bool) {
	cur := root
	for _, key := range keys {
		if cur == nil || cur.Kind != yaml.MappingNode {
			return nil, false
		}
		var found *yaml.Node
		for i := 0; i+1 < len(cur.Content); i += 2 {
			if cur.Content[i].Kind == yaml.ScalarNode && cur.Content[i].Value == key {
				found = cur.Content[i+1]
				break
			}
		}
		if found == nil {
			return nil, false
		}
		cur = found
	}
	return cur, true
}

func isYAMLNull(node *yaml.Node) bool {
	if node == nil {
		return true
	}
	return node.Kind == yaml.ScalarNode && node.Tag == "!!null"
}

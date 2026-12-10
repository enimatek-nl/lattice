package matrix

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"testing"
)

// FuzzCanonicalFormIsAFixedPoint asks the one question the signing specification rests on: is the
// canonical form of a document the same document twice.
//
// A homeserver signs the canonical form of an event and a peer verifies the canonical form of the
// bytes it received. If those two forms differ for the same decoded value - if a round trip through
// DecodeCanonical and CanonicalJSON moves a byte - then two servers hash one event differently, and
// what follows is not a crash but a federation that refuses handshakes it should accept, or accepts
// ones it should not. That is worth more fuzzing than the panic cases.
func FuzzCanonicalFormIsAFixedPoint(t *testing.F) {
	for _, seed := range []string{
		`{}`, `[]`, `null`, `1`, `"x"`, `{"b":1,"a":2}`, `{"a":{"c":[1,2,{"d":null}]}}`,
		`[1.0,1e9,-0.0,0.0000000000000000001,18446744073709551616,-1e-300]`,
		`{"":""}`, `{"a":[[[[[[[[[[[1]]]]]]]]]]]}`,
		`"\u0000\u001f\u007f\u2028\u2029\\"`, `{"~":"x","|":"y","\u0001":"z"}`,
		`{"event_id":"$x","unsigned":{"age":1},"signatures":{"a":{"ed25519:b":"c"}}}`,
	} {
		t.Add([]byte(seed))
	}

	t.Fuzz(func(t *testing.T, raw []byte) {
		value, err := DecodeCanonical(raw)
		if err != nil {
			// Refusing is a legal answer to anything that is not JSON.
			return
		}
		first, err := CanonicalJSON(value)
		if err != nil {
			// The encoder bounds its recursion, and a document too deep to sign is refused, not
			// half-written. Both are fine; a panic is not, and getting here without one is the point.
			return
		}
		again, err := DecodeCanonical(first)
		if err != nil {
			t.Fatalf("this server wrote a document it cannot read back: %v\n%s", err, fuzzClip(first))
		}
		second, err := CanonicalJSON(again)
		if err != nil {
			t.Fatalf("the canonical form failed to canonicalise: %v\n%s", err, fuzzClip(first))
		}
		if !bytes.Equal(first, second) {
			t.Fatalf("the canonical form is not a fixed point:\n first: %s\nsecond: %s",
				fuzzClip(first), fuzzClip(second))
		}
	})
}

// FuzzCanonicalOrderIsTheDocumentsOwn asks the same property from the side a peer can actually reach:
// two documents that differ only in the order their keys were typed must canonicalise identically,
// because a signature is made over the canonical form and a peer re-types JSON all the time.
func FuzzCanonicalOrderIsTheDocumentsOwn(t *testing.F) {
	t.Add("a", "b", "1")
	t.Add("z", "A", "null")
	t.Add("", "b", `"text"`)
	t.Add("~", "|", "[1,2]")

	t.Fuzz(func(t *testing.T, firstName, secondName, value string) {
		// Two names that are the same name is not a document typed in another order: a JSON object
		// carrying a key twice holds one key, and which value survives is JSON's decision (the last),
		// made before this server sees it.
		if firstName == secondName {
			return
		}
		// `value` is only legal as a JSON value if it parses, so anything else is skipped: the
		// question here is ordering, not whether a client may send prose.
		if !json.Valid([]byte(value)) {
			return
		}
		// The names go into the document escaped, the way a client's JSON does it. Splicing raw bytes
		// between two quotes is how this target first went red on a document that was not JSON at all,
		// and it also decides the next skip: a name that is not valid UTF-8 arrives here as the
		// replacement character, so two such names are one name by the time any server reads them.
		firstJSON, err := json.Marshal(firstName)
		if err != nil {
			t.Fatalf("escaping the first name: %v", err)
		}
		secondJSON, err := json.Marshal(secondName)
		if err != nil {
			t.Fatalf("escaping the second name: %v", err)
		}
		var seenFirst, seenSecond string
		if err := json.Unmarshal(firstJSON, &seenFirst); err != nil {
			t.Fatalf("reading the first name back: %v", err)
		}
		if err := json.Unmarshal(secondJSON, &seenSecond); err != nil {
			t.Fatalf("reading the second name back: %v", err)
		}
		if seenFirst == seenSecond {
			return
		}

		left := []byte(`{"` + string(firstJSON[1:len(firstJSON)-1]) + `":` + value +
			`,"` + string(secondJSON[1:len(secondJSON)-1]) + `":null}`)
		right := []byte(`{"` + string(secondJSON[1:len(secondJSON)-1]) + `":null,"` +
			string(firstJSON[1:len(firstJSON)-1]) + `":` + value + `}`)

		var a, b []byte
		leftValue := fuzzDecode(t, left)
		if leftValue == nil {
			return
		}
		if a, err = CanonicalJSON(leftValue); err != nil {
			return
		}
		rightValue := fuzzDecode(t, right)
		if rightValue == nil {
			return
		}
		if b, err = CanonicalJSON(rightValue); err != nil {
			return
		}

		if !bytes.Equal(a, b) {
			t.Fatalf("the same document typed in another key order canonicalises differently:\n %s\n %s",
				fuzzClip(a), fuzzClip(b))
		}
	})
}

// FuzzASignatureOnlyProvesTheBytesSigned checks the authentic half of verification: a signature made
// over an object verifies, and the same signature over anything else does not - whatever the object
// looks like, and whatever shape the attacker gives the sections that hold signatures.
func FuzzASignatureOnlyProvesTheBytesSigned(t *testing.F) {
	t.Add([]byte(`{"type":"m.room.create","sender":"@alice:test.server","content":{},"origin":"test.server"}`), "x")
	t.Add([]byte(`{"type":"m.room.member","content":{"membership":"join"},"unsigned":{"age":9}}`), "")
	t.Add([]byte(`{"signatures":"not an object"}`), "y")
	t.Add([]byte(`{"a":{"b":{"c":[1,2,3]}}}`), "\x00")

	// The pair that signs, and a pair that must never agree with it. Made once: `GenerateKey` has
	// ignored its `rand` argument since Go 1.20, so seeding it per input is a superstition - which is
	// exactly how this target first reported a false red, drawing "another key" from the same length
	// and getting the same key back.
	hostPublic, hostPrivate, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatalf("making the signing pair: %v", err)
	}
	otherPublic, _, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatalf("making the other pair: %v", err)
	}

	t.Fuzz(func(t *testing.T, objectRaw []byte, mutation string) {
		// Decoded straight into Object: verification reads its sections as an Object, and a decode
		// into `any` hands back an anonymous map that is not one - the difference is why this reads
		// the way a peer's document is read here rather than the way encoding/json likes it.
		var object Object
		if err := json.Unmarshal(objectRaw, &object); err != nil {
			return
		}
		// Garbage in the signed sections is refused. It may never be a success and may never crash.
		if err := VerifyEd25519Signature(object, mutation, mutation, hostPublic); err == nil &&
			!fuzzCarriesSignatureBy(object, mutation, mutation) {
			t.Fatalf("verification passed for a signature nobody placed there: %s", fuzzClip(objectRaw))
		}

		signature, err := SignEd25519(hostPrivate, object)
		if err != nil {
			return // too deep, or a value the canonical form refuses: nothing to attest
		}
		const signer, keyID = "@signer:test.server", "ed25519:key"
		signed := Object{}
		for key, value := range object {
			signed[key] = value
		}
		signed["signatures"] = Object{signer: Object{keyID: base64.RawStdEncoding.EncodeToString(signature)}}

		if err := VerifyEd25519Signature(signed, signer, keyID, hostPublic); err != nil {
			t.Fatalf("a signature made over this object does not verify it: %v\n%s", err, fuzzClip(objectRaw))
		}
		// The same bytes under another key are not the same statement.
		if bytes.Equal(otherPublic, hostPublic) {
			return // one pair in a blue moon; nothing to conclude from it
		}
		if err := VerifyEd25519Signature(signed, signer, keyID, otherPublic); err == nil {
			t.Fatalf("one signature verified two different keys: %s", fuzzClip(objectRaw))
		}

		// And one change to the object - not to the signature - must break it.
		tampered := Object{}
		for key, value := range signed {
			tampered[key] = value
		}
		tampered["org.example.mutation"] = mutation
		if err := VerifyEd25519Signature(tampered, signer, keyID, hostPublic); err == nil {
			t.Fatalf("a signature verified an object that carries a field the signer never saw: %s",
				fuzzClip(objectRaw))
		}
	})
}

// FuzzKeyAndSignatureDecodingRefuseAnything keeps the two decoders that sit in front of every peer
// document honest: they may refuse, they may not panic.
func FuzzKeyAndSignatureDecodingRefuseAnything(t *testing.F) {
	t.Add("a")
	t.Add("")
	t.Add("QkVRhwogB11nI6qROcdZXhH0BKqCvXFsBG1Q8hLm1E4")
	t.Add("!!!!")
	t.Add("ed25519:")
	t.Add("\x00\x01")

	t.Fuzz(func(t *testing.T, value string) {
		if key, err := DecodeEd25519Key(value); err == nil && len(key) != ed25519.PublicKeySize {
			t.Fatalf("DecodeEd25519Key accepted a key of %d bytes", len(key))
		}
		// The prefixed spelling is the one keys arrive over federation, so it gets the same question.
		if key, err := DecodeEd25519Key("ed25519:" + value); err == nil && len(key) != ed25519.PublicKeySize {
			t.Fatalf("DecodeEd25519Key accepted a prefixed key of %d bytes", len(key))
		}
		signature, err := DecodeSignature(value)
		if err == nil && len(signature) != ed25519.SignatureSize {
			t.Fatalf("DecodeSignature accepted a signature of %d bytes", len(signature))
		}
		_ = SignatureKeyID("ed25519", value)
	})
}

// fuzzCarriesSignatureBy reports whether the object really holds a signature under that signer and
// key id, which is the only way a successful verification could be legitimate.
func fuzzCarriesSignatureBy(object Object, signer, keyID string) bool {
	signatures, ok := object["signatures"].(Object)
	if !ok {
		return false
	}
	byKey, ok := signatures[signer].(Object)
	if !ok {
		return false
	}
	_, ok = byKey[keyID].(string)
	return ok
}

// fuzzDecode decodes a document for the ordering target, reporting nil for input that is not JSON so
// the caller can skip it rather than blame the encoder for it.
func fuzzDecode(t *testing.T, raw []byte) any {
	t.Helper()
	value, err := DecodeCanonical(raw)
	if err != nil {
		return nil
	}
	return value
}

func fuzzClip(raw []byte) string {
	const room = 240
	if len(raw) > room {
		return string(raw[:room]) + "…"
	}
	return string(raw)
}

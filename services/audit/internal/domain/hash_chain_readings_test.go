package domain

import (
	"testing"
	"time"

	"github.com/google/uuid"
)

// A service names no actor as nothing or as the zero UUID, and the store keeps
// neither (Insert writes NULL for both). A row read back therefore cannot say
// which one the event was hashed with: both have to verify.

func absentActorEvent(actor *uuid.UUID) *AuditEvent {
	return &AuditEvent{
		ID: uuid.New(), TenantID: uuid.New(), ActorType: ActorUser, ActorID: actor,
		Action: "user.login", Result: "denied",
		CreatedAt: time.Date(2026, 12, 12, 5, 0, 0, 0, time.UTC),
	}
}

func TestHashChain_AnAbsentIdentifierVerifiesAsNothingAndAsTheZeroUUID(t *testing.T) {
	setupHashChainForTest()
	zero := uuid.Nil
	forms := map[string]*uuid.UUID{"nothing": nil, "the zero UUID": &zero}
	for hashedAs, asHashed := range forms {
		hashed := absentActorEvent(asHashed)
		hashed.Hash = hashed.ComputeHash("")
		for readAs, asRead := range forms {
			read := *hashed
			read.ActorID = asRead
			if !read.VerifyHash("") {
				t.Errorf("hashed as %s, read as %s: not verified", hashedAs, readAs)
			}
			if hash, verified := read.LinkHash(""); !verified || hash != hashed.Hash {
				t.Errorf("hashed as %s, read as %s: LinkHash = %q, %v; want the stored hash, verified", hashedAs, readAs, hash, verified)
			}
		}
	}
}

func TestHashChain_OtherReadingsLetNothingThrough(t *testing.T) {
	setupHashChainForTest()
	zero := uuid.Nil

	// A changed field fails under every reading.
	hashed := absentActorEvent(nil)
	hashed.Hash = hashed.ComputeHash("")
	changed := *hashed
	changed.Action = "user.delete"
	if changed.VerifyHash("") {
		t.Error("a changed action verified")
	}
	if _, verified := changed.LinkHash(""); verified {
		t.Error("a changed action is a verified link")
	}

	// An event that names an actor is not read as one that does not.
	actor := uuid.New()
	named := absentActorEvent(&actor)
	named.Hash = named.ComputeHash("")
	for name, asRead := range map[string]*uuid.UUID{"nothing": nil, "the zero UUID": &zero} {
		read := *named
		read.ActorID = asRead
		if read.VerifyHash("") {
			t.Errorf("the actor replaced by %s verified", name)
		}
	}
	for _, other := range named.otherReadings() {
		if other.ActorID != named.ActorID {
			t.Error("an event that names its actor is read with another actor")
		}
	}
}

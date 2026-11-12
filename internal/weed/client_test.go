package weed

import (
	"context"
	"testing"
)

func TestAssignUploadDelete(t *testing.T) {
	fake := NewFake()
	defer fake.Close()
	c := New(fake.Master.URL, "000", false)
	ctx := context.Background()

	a, err := c.Assign(ctx, "photos", 4)
	if err != nil {
		t.Fatal(err)
	}
	if a.Auth != "test-token" || a.Fid == "" {
		t.Fatalf("assigned = %+v", a)
	}
	if err := c.Upload(ctx, a, []byte("hola")); err != nil {
		t.Fatal(err)
	}
	got, ok := fake.Blob(a.Fid)
	if !ok || string(got) != "hola" {
		t.Fatalf("blob = %q ok=%v", got, ok)
	}
	if err := c.Delete(ctx, a.Fid); err != nil {
		t.Fatal(err)
	}
	if _, ok := fake.Blob(a.Fid); ok {
		t.Fatal("blob still present")
	}
	assigns, uploads, deletes := fake.Counts()
	if assigns != 1 || uploads != 1 || deletes != 1 {
		t.Fatalf("counts assign=%d upload=%d delete=%d", assigns, uploads, deletes)
	}
}

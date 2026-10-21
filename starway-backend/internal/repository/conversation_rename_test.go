package repository

import (
	"context"
	"errors"
	"testing"
)

func TestConversationRepository_Rename(t *testing.T) {
	pool := setupTestDB(t)
	owner := createConversationRepositoryUser(t, pool, "rename_owner")
	other := createConversationRepositoryUser(t, pool, "rename_other")
	repo := NewConversationRepository(pool)
	ctx := context.Background()
	created, err := repo.Create(ctx, owner, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	updated, err := repo.Rename(ctx, created.ID, owner, "导数专题", created.Version)
	if err != nil {
		t.Fatal(err)
	}
	stored, err := repo.GetByID(ctx, created.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Title == nil || *stored.Title != "导数专题" || updated.Version != created.Version+1 || stored.Version != updated.Version || stored.NextMessageSequence != created.NextMessageSequence {
		t.Fatal("rename was not persisted without changing message sequence")
	}
	for _, tc := range []struct {
		name, user string
		version    int
	}{
		{"stale_version", owner, created.Version},
		{"other_owner", other, updated.Version},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result, err := repo.Rename(ctx, created.ID, tc.user, "不得保存", tc.version)
			if !errors.Is(err, ErrConversationUpdateConflict) || result != nil {
				t.Fatal("invalid rename was accepted")
			}
		})
	}
	t.Run("concurrent_compare_and_swap", func(t *testing.T) {
		fresh, err := repo.Create(ctx, owner, nil, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		start := make(chan struct{})
		results := make(chan error, 2)
		for _, title := range []string{"并发A", "并发B"} {
			go func(title string) {
				<-start
				_, err := repo.Rename(ctx, fresh.ID, owner, title, fresh.Version)
				results <- err
			}(title)
		}
		close(start)
		var success, conflict int
		for i := 0; i < 2; i++ {
			err := <-results
			if err == nil {
				success++
			} else if errors.Is(err, ErrConversationUpdateConflict) {
				conflict++
			} else {
				t.Fatal(err)
			}
		}
		latest, err := repo.GetByID(ctx, fresh.ID)
		if err != nil {
			t.Fatal(err)
		}
		if success != 1 || conflict != 1 || latest.Version != fresh.Version+1 {
			t.Fatal("concurrent rename did not preserve CAS")
		}
	})
	// 类型隔离由 UPDATE 自身保证，不能只依赖服务层的提前读取。
	if _, err := pool.Exec(ctx, "UPDATE conversations SET conversation_type='review' WHERE id=$1", created.ID); err != nil {
		t.Fatal(err)
	}
	if result, err := repo.Rename(ctx, created.ID, owner, "不得修改复习会话", updated.Version); !errors.Is(err, ErrConversationUpdateConflict) || result != nil {
		t.Fatal("review conversation was renamed")
	}
	if _, err := pool.Exec(ctx, "UPDATE conversations SET conversation_type='main', deleted_at=NOW() WHERE id=$1", created.ID); err != nil {
		t.Fatal(err)
	}
	if result, err := repo.Rename(ctx, created.ID, owner, "不得修改已删除会话", updated.Version); !errors.Is(err, ErrConversationUpdateConflict) || result != nil {
		t.Fatal("deleted conversation was renamed")
	}
}

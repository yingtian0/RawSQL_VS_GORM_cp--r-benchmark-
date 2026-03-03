package benchmark

import (
	"context"
	"database/sql"
	"fmt"
	"log"
	"math/rand"
	"os"
	"strconv"
	"sync"
	"testing"
	"time"

	_ "github.com/go-sql-driver/mysql"
	"gorm.io/driver/mysql"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

type User struct {
	ID         int       `gorm:"column:id;primaryKey;autoIncrement"`
	Name       string    `gorm:"column:name"`
	Email      string    `gorm:"column:email"`
	Age        int       `gorm:"column:age"`
	Department string    `gorm:"column:department"`
	CreatedAt  time.Time `gorm:"column:created_at"`
	UpdatedAt  time.Time `gorm:"column:updated_at"`
}

func (User) TableName() string { return "users" }

type Post struct {
	ID        int       `gorm:"column:id;primaryKey;autoIncrement"`
	UserID    int       `gorm:"column:user_id"`
	Title     string    `gorm:"column:title"`
	Body      string    `gorm:"column:body"`
	Status    string    `gorm:"column:status"`
	CreatedAt time.Time `gorm:"column:created_at"`
	UpdatedAt time.Time `gorm:"column:updated_at"`
}

func (Post) TableName() string { return "posts" }

type Comment struct {
	ID        int       `gorm:"column:id;primaryKey;autoIncrement"`
	PostID    int       `gorm:"column:post_id"`
	UserID    int       `gorm:"column:user_id"`
	Body      string    `gorm:"column:body"`
	CreatedAt time.Time `gorm:"column:created_at"`
}

func (Comment) TableName() string { return "comments" }

type PostWithCommentsCount struct {
	ID            int       `gorm:"column:id"`
	UserID        int       `gorm:"column:user_id"`
	Title         string    `gorm:"column:title"`
	Status        string    `gorm:"column:status"`
	CreatedAt     time.Time `gorm:"column:created_at"`
	CommentsCount int       `gorm:"column:comments_count"`
}

type benchContext struct {
	sqlDB     *sql.DB
	gormDB    *gorm.DB
	maxUserID int
	maxPostID int
}

var (
	setupOnce sync.Once
	setupErr  error
	benchCtx  benchContext
)

func dsn() string {
	if v := os.Getenv("MYSQL_DSN"); v != "" {
		return v
	}
	return "root:rootpass@tcp(127.0.0.1:3306)/go-db?parseTime=true&multiStatements=true"
}

func getEnvInt(key string, fallback int) int {
	v := os.Getenv(key)
	if v == "" {
		return fallback
	}
	n, err := strconv.Atoi(v)
	if err != nil || n <= 0 {
		return fallback
	}
	return n
}

func setup(b *testing.B) benchContext {
	b.Helper()

	setupOnce.Do(func() {
		setupErr = initBenchmarkData()
	})

	if setupErr != nil {
		b.Skipf("benchmark setup skipped: %v", setupErr)
	}
	return benchCtx
}

func initBenchmarkData() error {
	raw, err := sql.Open("mysql", dsn())
	if err != nil {
		return err
	}

	raw.SetMaxOpenConns(50)
	raw.SetMaxIdleConns(20)
	raw.SetConnMaxLifetime(5 * time.Minute)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := raw.PingContext(ctx); err != nil {
		_ = raw.Close()
		return err
	}

	gormDB, err := gorm.Open(mysql.Open(dsn()), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		_ = raw.Close()
		return err
	}

	if err := createTables(raw); err != nil {
		_ = raw.Close()
		return err
	}

	if err := seedIfNeeded(raw); err != nil {
		_ = raw.Close()
		return err
	}

	if err := raw.QueryRow(`SELECT COALESCE(MAX(id), 0) FROM users`).Scan(&benchCtx.maxUserID); err != nil {
		_ = raw.Close()
		return err
	}
	if err := raw.QueryRow(`SELECT COALESCE(MAX(id), 0) FROM posts`).Scan(&benchCtx.maxPostID); err != nil {
		_ = raw.Close()
		return err
	}

	if benchCtx.maxUserID == 0 || benchCtx.maxPostID == 0 {
		_ = raw.Close()
		return fmt.Errorf("seed data is empty")
	}

	benchCtx.sqlDB = raw
	benchCtx.gormDB = gormDB
	log.Printf("benchmark initialized: users=%d posts=%d", benchCtx.maxUserID, benchCtx.maxPostID)
	return nil
}

func createTables(db *sql.DB) error {
	queries := []string{
		`CREATE TABLE IF NOT EXISTS users (
			id INT AUTO_INCREMENT PRIMARY KEY,
			name VARCHAR(100) NOT NULL,
			email VARCHAR(100) UNIQUE NOT NULL,
			age INT,
			department VARCHAR(50),
			created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP,
			updated_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP
		)`,
		`CREATE TABLE IF NOT EXISTS posts (
			id INT AUTO_INCREMENT PRIMARY KEY,
			user_id INT NOT NULL,
			title VARCHAR(200) NOT NULL,
			body TEXT,
			status VARCHAR(20) NOT NULL DEFAULT 'draft',
			created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP,
			updated_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP,
			INDEX idx_posts_user_created (user_id, created_at),
			INDEX idx_posts_created (created_at)
		)`,
		`CREATE TABLE IF NOT EXISTS comments (
			id INT AUTO_INCREMENT PRIMARY KEY,
			post_id INT NOT NULL,
			user_id INT NOT NULL,
			body VARCHAR(255) NOT NULL,
			created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP,
			INDEX idx_comments_post (post_id)
		)`,
	}

	for _, q := range queries {
		if _, err := db.Exec(q); err != nil {
			return err
		}
	}
	return nil
}

func seedIfNeeded(db *sql.DB) error {
	var usersCount int
	if err := db.QueryRow(`SELECT COUNT(*) FROM users`).Scan(&usersCount); err != nil {
		return err
	}
	if usersCount > 0 {
		return nil
	}

	userN := getEnvInt("BENCH_USERS", 2000)
	postsPerUser := getEnvInt("BENCH_POSTS_PER_USER", 10)
	commentsPerPost := getEnvInt("BENCH_COMMENTS_PER_POST", 3)

	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = tx.Rollback()
		}
	}()

	userStmt, err := tx.Prepare(`INSERT INTO users (name, email, age, department) VALUES (?, ?, ?, ?)`)
	if err != nil {
		return err
	}
	defer userStmt.Close()

	for i := 1; i <= userN; i++ {
		_, err = userStmt.Exec(
			fmt.Sprintf("User %d", i),
			fmt.Sprintf("user%06d@example.com", i),
			20+(i%30),
			fmt.Sprintf("Dept-%d", i%8),
		)
		if err != nil {
			return err
		}
	}

	postStmt, err := tx.Prepare(`INSERT INTO posts (user_id, title, body, status) VALUES (?, ?, ?, ?)`)
	if err != nil {
		return err
	}
	defer postStmt.Close()

	postID := 0
	for uid := 1; uid <= userN; uid++ {
		for p := 0; p < postsPerUser; p++ {
			status := "published"
			if p%3 == 0 {
				status = "draft"
			}
			_, err = postStmt.Exec(uid, fmt.Sprintf("Post %d-%d", uid, p+1), "body", status)
			if err != nil {
				return err
			}
			postID++
		}
	}

	commentStmt, err := tx.Prepare(`INSERT INTO comments (post_id, user_id, body) VALUES (?, ?, ?)`)
	if err != nil {
		return err
	}
	defer commentStmt.Close()

	for pid := 1; pid <= postID; pid++ {
		for c := 0; c < commentsPerPost; c++ {
			uid := ((pid + c) % userN) + 1
			_, err = commentStmt.Exec(pid, uid, fmt.Sprintf("Comment %d-%d", pid, c+1))
			if err != nil {
				return err
			}
		}
	}

	if err = tx.Commit(); err != nil {
		return err
	}

	log.Printf("seed completed: users=%d posts=%d comments=%d", userN, userN*postsPerUser, userN*postsPerUser*commentsPerPost)
	return nil
}

func makeIDs(n, max int) []int {
	ids := make([]int, n)
	r := rand.New(rand.NewSource(42))
	for i := 0; i < n; i++ {
		ids[i] = r.Intn(max) + 1
	}
	return ids
}

func makeIDPool(max int) []int {
	return makeIDs(65536, max)
}

func reportOpsPerSec(b *testing.B) {
	elapsed := b.Elapsed().Seconds()
	if elapsed > 0 {
		b.ReportMetric(float64(b.N)/elapsed, "ops/s")
	}
}

func BenchmarkGetUserByID(b *testing.B) {
	ctx := setup(b)
	ids := makeIDPool(ctx.maxUserID)

	b.Run("raw_sql", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			id := ids[i%len(ids)]
			var u User
			if err := ctx.sqlDB.QueryRow(`SELECT id, name, email, age, department, created_at, updated_at FROM users WHERE id = ?`, id).
				Scan(&u.ID, &u.Name, &u.Email, &u.Age, &u.Department, &u.CreatedAt, &u.UpdatedAt); err != nil {
				b.Fatal(err)
			}
		}
		reportOpsPerSec(b)
	})

	b.Run("gorm", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			id := ids[i%len(ids)]
			var u User
			if err := ctx.gormDB.First(&u, id).Error; err != nil {
				b.Fatal(err)
			}
		}
		reportOpsPerSec(b)
	})
}

func BenchmarkListPostsByUser(b *testing.B) {
	ctx := setup(b)
	ids := makeIDPool(ctx.maxUserID)

	b.Run("raw_sql", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			id := ids[i%len(ids)]
			rows, err := ctx.sqlDB.Query(`SELECT id, user_id, title, body, status, created_at, updated_at FROM posts WHERE user_id = ? ORDER BY created_at DESC LIMIT 20`, id)
			if err != nil {
				b.Fatal(err)
			}
			for rows.Next() {
				var p Post
				if err := rows.Scan(&p.ID, &p.UserID, &p.Title, &p.Body, &p.Status, &p.CreatedAt, &p.UpdatedAt); err != nil {
					_ = rows.Close()
					b.Fatal(err)
				}
			}
			if err := rows.Err(); err != nil {
				_ = rows.Close()
				b.Fatal(err)
			}
			_ = rows.Close()
		}
		reportOpsPerSec(b)
	})

	b.Run("gorm", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			id := ids[i%len(ids)]
			var posts []Post
			if err := ctx.gormDB.Where("user_id = ?", id).Order("created_at DESC").Limit(20).Find(&posts).Error; err != nil {
				b.Fatal(err)
			}
		}
		reportOpsPerSec(b)
	})
}

func BenchmarkListPostsWithCommentsCount(b *testing.B) {
	ctx := setup(b)

	b.Run("raw_sql", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			rows, err := ctx.sqlDB.Query(`
				SELECT p.id, p.user_id, p.title, p.status, p.created_at, COUNT(c.id) AS comments_count
				FROM posts p
				LEFT JOIN comments c ON c.post_id = p.id
				GROUP BY p.id, p.user_id, p.title, p.status, p.created_at
				ORDER BY p.created_at DESC
				LIMIT 50`)
			if err != nil {
				b.Fatal(err)
			}
			for rows.Next() {
				var r PostWithCommentsCount
				if err := rows.Scan(&r.ID, &r.UserID, &r.Title, &r.Status, &r.CreatedAt, &r.CommentsCount); err != nil {
					_ = rows.Close()
					b.Fatal(err)
				}
			}
			if err := rows.Err(); err != nil {
				_ = rows.Close()
				b.Fatal(err)
			}
			_ = rows.Close()
		}
		reportOpsPerSec(b)
	})

	b.Run("gorm", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			var rows []PostWithCommentsCount
			if err := ctx.gormDB.Table("posts p").
				Select("p.id, p.user_id, p.title, p.status, p.created_at, COUNT(c.id) AS comments_count").
				Joins("LEFT JOIN comments c ON c.post_id = p.id").
				Group("p.id, p.user_id, p.title, p.status, p.created_at").
				Order("p.created_at DESC").
				Limit(50).
				Scan(&rows).Error; err != nil {
				b.Fatal(err)
			}
		}
		reportOpsPerSec(b)
	})
}

func BenchmarkCreatePostWith2CommentsTx(b *testing.B) {
	ctx := setup(b)
	userIDs := makeIDPool(ctx.maxUserID)

	b.Run("raw_sql", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			uid := userIDs[i%len(userIDs)]
			tx, err := ctx.sqlDB.Begin()
			if err != nil {
				b.Fatal(err)
			}
			res, err := tx.Exec(`INSERT INTO posts (user_id, title, body, status) VALUES (?, ?, ?, 'draft')`, uid, "bench post", "bench body")
			if err != nil {
				_ = tx.Rollback()
				b.Fatal(err)
			}
			pid, err := res.LastInsertId()
			if err != nil {
				_ = tx.Rollback()
				b.Fatal(err)
			}
			if _, err = tx.Exec(`INSERT INTO comments (post_id, user_id, body) VALUES (?, ?, ?), (?, ?, ?)`, pid, uid, "c1", pid, uid, "c2"); err != nil {
				_ = tx.Rollback()
				b.Fatal(err)
			}
			if err = tx.Commit(); err != nil {
				b.Fatal(err)
			}
		}
		reportOpsPerSec(b)
	})

	b.Run("gorm", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			uid := userIDs[i%len(userIDs)]
			err := ctx.gormDB.Transaction(func(tx *gorm.DB) error {
				p := Post{UserID: uid, Title: "bench post", Body: "bench body", Status: "draft"}
				if err := tx.Create(&p).Error; err != nil {
					return err
				}
				comments := []Comment{{PostID: p.ID, UserID: uid, Body: "c1"}, {PostID: p.ID, UserID: uid, Body: "c2"}}
				if err := tx.Create(&comments).Error; err != nil {
					return err
				}
				return nil
			})
			if err != nil {
				b.Fatal(err)
			}
		}
		reportOpsPerSec(b)
	})
}

func BenchmarkUpdatePostStatus(b *testing.B) {
	ctx := setup(b)
	ids := makeIDPool(ctx.maxPostID)

	b.Run("raw_sql", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			id := ids[i%len(ids)]
			status := "published"
			if i%2 == 0 {
				status = "draft"
			}
			if _, err := ctx.sqlDB.Exec(`UPDATE posts SET status = ? WHERE id = ?`, status, id); err != nil {
				b.Fatal(err)
			}
		}
		reportOpsPerSec(b)
	})

	b.Run("gorm", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			id := ids[i%len(ids)]
			status := "published"
			if i%2 == 0 {
				status = "draft"
			}
			if err := ctx.gormDB.Model(&Post{}).Where("id = ?", id).Update("status", status).Error; err != nil {
				b.Fatal(err)
			}
		}
		reportOpsPerSec(b)
	})
}

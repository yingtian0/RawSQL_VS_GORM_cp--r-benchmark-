# Go Benchmark: Raw SQL vs GORM

MySQL 8 を使って、以下5ユースケースを `database/sql` と `GORM` で比較するベンチプロジェクトです。

- GetUserByID
- ListPostsByUser
- ListPostsWithCommentsCount
- CreatePostWith2CommentsTx
- UpdatePostStatus

## 1. DB 起動

```bash
docker compose up -d
```

接続先デフォルト:

- host: `127.0.0.1`
- port: `3306`
- database: `go-db`
- user: `root`
- password: `rootpass`

必要なら `MYSQL_DSN` で上書きできます。

## 2. ベンチ実行

```bash
go test -bench . -benchmem -run ^$
```

## 3. 計測指標

各ケースで以下を出力します。

- スループット: `ops/s`
- 1回あたり時間: `ns/op`
- 単位時間あたり: `ops/s`

## 4. シード調整 (任意)

初回のみデータを自動投入します。

```bash
BENCH_USERS=2000 BENCH_POSTS_PER_USER=10 BENCH_COMMENTS_PER_POST=3 go test -bench BenchmarkGetUserByID -run ^$
```

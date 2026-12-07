module github.com/unheaded/unheaded

go 1.24

require (
	github.com/rs/zerolog v1.35.1
	golang.org/x/sys v0.49.0
	"gopkg.in/yaml.v3" v3.0.1 // a comment
	github.com/mattn/go-isatty v0.0.20 // indirect
	github.com/unheaded/doomgeneric v0.0.0
	example.com/local v0.0.0
	github.com/unheaded/unheaded/sub v0.0.0
)

require github.com/lib/pq v1.12.3

require golang.org/x/text v0.43.0 // indirect; deprecated

replace github.com/unheaded/doomgeneric => ../projects/doomgeneric/unheaded

replace (
	example.com/local => ./local
	golang.org/x/sys v0.49.0 => golang.org/x/sys v0.50.0
)

exclude github.com/bad/mod v1.0.0

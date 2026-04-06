# fmover

Organize files into `YYYY/MM/DD` directory structure based on file timestamps.

By default uses modification time. Source directories are removed after move.

## Build

```sh
./build.sh          # prod (stripped, trimpath)
./build.sh debug    # debug (no inlining, full symbols)
```

## Usage

```
fmover [-r] [-c] [-keepdir] [-ctime] [-conflict mode] [-w N] [-p interval] -d <dest> -s <source> [-s <source> ...]
```

## Options

| Flag | Description |
|------|-------------|
| `-s <dir>` | Source directory (repeatable) |
| `-d <dir>` | Destination directory |
| `-r` | Recurse into subdirectories |
| `-c` | Copy instead of move (keeps sources) |
| `-keepdir` | Keep source directories after move |
| `-conflict <mode>` | Conflict resolution: `overwrite` (default), `skip`, `rename` |
| `-ctime` | Use creation time instead of modification time |
| `-w N` | Number of workers (default 4) |
| `-p <interval>` | Progress reporting interval (e.g. `1s`, `500ms`) |

## Examples

Move files from one source:

```sh
fmover -s ~/Downloads -d ~/sorted
```

Copy from multiple sources with progress:

```sh
fmover -c -s ~/Photos -s /mnt/sdcard/DCIM -d ~/archive -p 1s
```

Recursive move with 8 workers using creation time:

```sh
fmover -r -ctime -w 8 -s /data/incoming -d /data/sorted
```

## Output structure

```
dest/
  2024/
    03/
      15/
        photo.jpg
    11/
      02/
        document.pdf
  2025/
    01/
      20/
        notes.txt
```

## Notes

- Cross-device moves are handled via copy + remove
- Directory creation is mutex-protected to prevent races between workers
- `-ctime` requires filesystem support for birth time (Linux `statx`)
- Source directories are deleted after move unless `-c` or `-keepdir` is used
- Progress is printed to stderr so it doesn't interfere with log output

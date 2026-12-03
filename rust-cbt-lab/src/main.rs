use std::env;
use std::fs::{self, File, OpenOptions};
use std::io::{self, BufWriter, Read, Seek, SeekFrom, Write};
use std::path::PathBuf;

const BLOCK: u64 = 1024 * 1024;
const PAGE: u64 = 64 * 1024 * 1024;
const MAX_MAP_BYTES: u64 = 64 * 1024 * 1024;

struct MapLimitWriter<W> {
    inner: W,
    remaining: u64,
}

impl<W: Write> Write for MapLimitWriter<W> {
    fn write(&mut self, buf: &[u8]) -> io::Result<usize> {
        if buf.len() as u64 > self.remaining {
            return Err(io::Error::new(
                io::ErrorKind::InvalidData,
                "CBT map exceeds the Go consumer's 64 MiB limit",
            ));
        }
        let written = self.inner.write(buf)?;
        self.remaining -= written as u64;
        Ok(written)
    }

    fn flush(&mut self) -> io::Result<()> {
        self.inner.flush()
    }
}

fn valid_hex(value: &str, bytes: usize) -> bool {
    value.len() == bytes * 2 && value.bytes().all(|b| b.is_ascii_hexdigit())
}

// Emit the version 1 map consumed by internal/replication.CBTMap. Pages are
// streamed so a 10 TB disk does not require a disk-sized in-memory structure.
fn emit_map(args: &[String]) -> io::Result<()> {
    if args.len() != 8 {
        return Err(io::Error::new(
            io::ErrorKind::InvalidInput,
            "usage: rust-cbt-lab emit-map <disk-guid-hex> <base-sha256> <base-checkpoint> <final-checkpoint> <size-bytes> <sector-size> <offsets-csv> <output>",
        ));
    }
    let (guid, base_hash, base_cp, final_cp) = (&args[0], &args[1], &args[2], &args[3]);
    let size: u64 = args[4]
        .parse()
        .map_err(|_| io::Error::new(io::ErrorKind::InvalidInput, "invalid disk size"))?;
    let sector: u64 = args[5]
        .parse()
        .map_err(|_| io::Error::new(io::ErrorKind::InvalidInput, "invalid sector size"))?;
    if !valid_hex(guid, 16)
        || !valid_hex(base_hash, 32)
        || base_cp.is_empty()
        || final_cp.is_empty()
        || base_cp == final_cp
        || !base_cp
            .bytes()
            .all(|b| b.is_ascii_alphanumeric() || b"-_:.".contains(&b))
        || !final_cp
            .bytes()
            .all(|b| b.is_ascii_alphanumeric() || b"-_:.".contains(&b))
        || size == 0
        || ![512, 4096].contains(&sector)
        || size % sector != 0
    {
        return Err(io::Error::new(
            io::ErrorKind::InvalidInput,
            "invalid map identity, checkpoint, or geometry",
        ));
    }
    let mut offsets = if args[6].is_empty() {
        Vec::new()
    } else {
        args[6]
            .split(',')
            .map(|s| {
                s.parse::<u64>().map_err(|_| {
                    io::Error::new(io::ErrorKind::InvalidInput, "invalid candidate offset")
                })
            })
            .collect::<io::Result<Vec<_>>>()?
    };
    offsets.sort_unstable();
    offsets.dedup();
    if offsets.iter().any(|o| *o % BLOCK != 0 || *o >= size) {
        return Err(io::Error::new(
            io::ErrorKind::InvalidInput,
            "candidate offsets must be 1 MiB aligned and inside the disk",
        ));
    }

    let output_path = &args[7];
    let file = OpenOptions::new()
        .create_new(true)
        .write(true)
        .open(output_path)?;
    let mut out = BufWriter::new(MapLimitWriter {
        inner: file,
        remaining: MAX_MAP_BYTES,
    });
    let result = (|| -> io::Result<()> {
        write!(
            out,
            "{{\"version\":1,\"provider\":\"windows-storage-filter\",\"diskId\":\"{}\",\"baseSnapshot\":\"\",\"finalSnapshot\":\"\",\"baseChangeId\":\"\",\"baseSha256\":\"{}\",\"size\":{},\"sectorSize\":{},\"pages\":[",
            guid.to_ascii_lowercase(),
            base_hash.to_ascii_lowercase(),
            size,
            sector
        )?;
        let mut page_start = 0;
        let mut candidate = 0;
        let mut first_page = true;
        while page_start < size {
            let length = (size - page_start).min(PAGE);
            if !first_page {
                write!(out, ",")?;
            }
            first_page = false;
            write!(
                out,
                "{{\"offset\":{},\"length\":{},\"changed\":[",
                page_start, length
            )?;
            let mut first_range = true;
            while candidate < offsets.len() && offsets[candidate] < page_start + length {
                let offset = offsets[candidate];
                if !first_range {
                    write!(out, ",")?;
                }
                first_range = false;
                write!(
                    out,
                    "{{\"offset\":{},\"length\":{}}}",
                    offset,
                    (size - offset).min(BLOCK)
                )?;
                candidate += 1;
            }
            write!(out, "]}}")?;
            page_start += length;
        }
        write!(
            out,
            "],\"windows\":{{\"baseCheckpoint\":\"{}\",\"finalCheckpoint\":\"{}\",\"continuous\":true,\"cleanShutdown\":true}}}}",
            base_cp, final_cp
        )?;
        out.flush()?;
        Ok(())
    })();
    drop(out);
    if result.is_err() {
        let _ = fs::remove_file(output_path);
    }
    result
}

#[derive(Debug, PartialEq, Eq)]
struct Stats {
    actual_changed: Vec<u64>,
    candidates: Vec<u64>,
    missed: Vec<u64>,
    false_positives: Vec<u64>,
    candidate_source_bytes: u64,
}

fn changed_blocks(base: &mut File, current: &mut File, size: u64) -> io::Result<Vec<u64>> {
    let mut changed = Vec::new();
    let mut old = vec![0; BLOCK as usize];
    let mut new = vec![0; BLOCK as usize];
    let mut offset = 0;
    while offset < size {
        let length = (size - offset).min(BLOCK) as usize;
        base.seek(SeekFrom::Start(offset))?;
        current.seek(SeekFrom::Start(offset))?;
        base.read_exact(&mut old[..length])?;
        current.read_exact(&mut new[..length])?;
        if old[..length] != new[..length] {
            changed.push(offset);
        }
        offset += length as u64;
    }
    Ok(changed)
}

fn qualify(base_path: &PathBuf, current_path: &PathBuf, candidates: &[u64]) -> io::Result<Stats> {
    let mut base = File::open(base_path)?;
    let mut current = File::open(current_path)?;
    let size = base.metadata()?.len();
    if current.metadata()?.len() != size || size == 0 {
        return Err(io::Error::new(
            io::ErrorKind::InvalidInput,
            "image sizes differ or are empty",
        ));
    }
    if candidates
        .iter()
        .any(|offset| *offset >= size || *offset % BLOCK != 0)
        || candidates.windows(2).any(|pair| pair[0] >= pair[1])
    {
        return Err(io::Error::new(
            io::ErrorKind::InvalidInput,
            "candidate offsets must be sorted, unique, aligned, and in range",
        ));
    }

    let actual = changed_blocks(&mut base, &mut current, size)?;
    let missed: Vec<_> = actual
        .iter()
        .copied()
        .filter(|offset| candidates.binary_search(offset).is_err())
        .collect();
    let false_positives: Vec<_> = candidates
        .iter()
        .copied()
        .filter(|offset| actual.binary_search(offset).is_err())
        .collect();
    let candidate_source_bytes = candidates
        .iter()
        .map(|offset| (size - offset).min(BLOCK))
        .sum();
    Ok(Stats {
        actual_changed: actual,
        candidates: candidates.to_vec(),
        missed,
        false_positives,
        candidate_source_bytes,
    })
}

fn run() -> io::Result<()> {
    let mut root = env::temp_dir();
    root.push(format!("rust-cbt-lab-{}", std::process::id()));
    fs::create_dir_all(&root)?;
    let base_path = root.join("base.raw");
    let current_path = root.join("current.raw");
    let size = BLOCK * 4 + 4096;
    let mut base = OpenOptions::new()
        .create(true)
        .truncate(true)
        .write(true)
        .open(&base_path)?;
    base.set_len(size)?;
    base.seek(SeekFrom::Start(0))?;
    let chunk = vec![0x5a; BLOCK as usize];
    for _ in 0..4 {
        base.write_all(&chunk)?;
    }
    base.write_all(&vec![0x5a; 4096])?;
    base.sync_all()?;
    fs::copy(&base_path, &current_path)?;

    let mut current = OpenOptions::new()
        .read(true)
        .write(true)
        .open(&current_path)?;
    current.seek(SeekFrom::Start(BLOCK + 17))?;
    current.write_all(b"changed block one")?;
    current.seek(SeekFrom::Start(BLOCK * 3))?;
    current.write_all(b"changed block three")?;
    current.seek(SeekFrom::Start(size - 1))?;
    current.write_all(&[0x11])?;
    current.sync_all()?;
    drop((base, current));

    let stats = qualify(&base_path, &current_path, &[BLOCK, BLOCK * 3, BLOCK * 4])?;
    println!("qualification: {stats:#?}");
    if !stats.missed.is_empty() || stats.actual_changed != vec![BLOCK, BLOCK * 3, BLOCK * 4] {
        return Err(io::Error::other(
            "candidate map failed to cover all changed blocks",
        ));
    }
    let missing = qualify(&base_path, &current_path, &[BLOCK])?;
    println!("deliberate omission: missed={:?}", missing.missed);
    if missing.missed != vec![BLOCK * 3, BLOCK * 4] {
        return Err(io::Error::other(
            "qualification did not detect deliberately omitted blocks",
        ));
    }
    println!("PASS: CBT candidates cover all changed blocks; omitted candidates are detected.");
    Ok(())
}

fn qualify_command(args: &[String]) -> io::Result<()> {
    if args.len() != 3 {
        return Err(io::Error::new(
            io::ErrorKind::InvalidInput,
            "usage: rust-cbt-lab qualify <base.raw> <current.raw> <offsets-csv>",
        ));
    }
    let candidates = if args[2].is_empty() {
        Vec::new()
    } else {
        args[2]
            .split(',')
            .map(|value| {
                value.parse::<u64>().map_err(|_| {
                    io::Error::new(io::ErrorKind::InvalidInput, "invalid candidate offset")
                })
            })
            .collect::<io::Result<Vec<_>>>()?
    };
    let stats = qualify(
        &PathBuf::from(&args[0]),
        &PathBuf::from(&args[1]),
        &candidates,
    )?;
    let matched = stats.missed.is_empty();
    println!(
        "{{\"qualified\":{},\"actualChanged\":{},\"candidates\":{},\"missed\":{},\"falsePositives\":{},\"candidateSourceBytes\":{}}}",
        matched,
        json_offsets(&stats.actual_changed),
        json_offsets(&stats.candidates),
        json_offsets(&stats.missed),
        json_offsets(&stats.false_positives),
        stats.candidate_source_bytes,
    );
    if !matched {
        return Err(io::Error::other("candidate map missed changed blocks"));
    }
    Ok(())
}

fn json_offsets(offsets: &[u64]) -> String {
    let values = offsets
        .iter()
        .map(u64::to_string)
        .collect::<Vec<_>>()
        .join(",");
    format!("[{values}]")
}

fn main() {
    let args: Vec<String> = env::args().skip(1).collect();
    match args.first().map(String::as_str) {
        Some("emit-map") => {
            if let Err(error) = emit_map(&args[1..]) {
                eprintln!("FAIL: {error}");
                std::process::exit(1);
            }
        }
        Some("qualify") => {
            if let Err(error) = qualify_command(&args[1..]) {
                eprintln!("FAIL: {error}");
                std::process::exit(1);
            }
        }
        Some("help") | Some("--help") | Some("-h") => {
            println!(
                "rust-cbt-lab <qualify|emit-map> ...\nqualify <base.raw> <current.raw> <offsets-csv>\nemit-map <disk-guid-hex> <base-sha256> <base-checkpoint> <final-checkpoint> <size-bytes> <sector-size> <offsets-csv> <output>"
            );
        }
        _ => {
            if let Err(error) = run() {
                eprintln!("FAIL: {error}");
                std::process::exit(1);
            }
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::time::{SystemTime, UNIX_EPOCH};

    fn images(base: &[u8], current: &[u8]) -> (PathBuf, PathBuf, PathBuf) {
        let nonce = SystemTime::now()
            .duration_since(UNIX_EPOCH)
            .unwrap()
            .as_nanos();
        let dir = env::temp_dir().join(format!("rust-cbt-test-{}-{nonce}", std::process::id()));
        fs::create_dir_all(&dir).unwrap();
        let base_path = dir.join("base.raw");
        let current_path = dir.join("current.raw");
        fs::write(&base_path, base).unwrap();
        fs::write(&current_path, current).unwrap();
        (dir, base_path, current_path)
    }

    #[test]
    fn qualification_covers_full_and_partial_final_blocks() {
        let size = (BLOCK * 2 + 4096) as usize;
        let base = vec![0x31; size];
        let mut current = base.clone();
        current[BLOCK as usize + 11] ^= 0xff;
        current[size - 1] ^= 0xff;
        let (dir, base_path, current_path) = images(&base, &current);

        let stats = qualify(&base_path, &current_path, &[BLOCK, BLOCK * 2]).unwrap();
        assert_eq!(stats.actual_changed, vec![BLOCK, BLOCK * 2]);
        assert!(stats.missed.is_empty());
        assert!(stats.false_positives.is_empty());
        assert_eq!(stats.candidate_source_bytes, BLOCK + 4096);

        let _ = fs::remove_dir_all(dir);
    }

    #[test]
    fn qualification_reports_omitted_changed_blocks() {
        let base = vec![0; (BLOCK * 2) as usize];
        let mut current = base.clone();
        current[BLOCK as usize] = 1;
        let (dir, base_path, current_path) = images(&base, &current);

        let stats = qualify(&base_path, &current_path, &[]).unwrap();
        assert_eq!(stats.missed, vec![BLOCK]);

        let _ = fs::remove_dir_all(dir);
    }

    #[test]
    fn qualification_rejects_mismatched_sizes_and_invalid_offsets() {
        let base = vec![0; (BLOCK * 2) as usize];
        let current = vec![0; BLOCK as usize];
        let (dir, base_path, current_path) = images(&base, &current);
        assert!(qualify(&base_path, &current_path, &[]).is_err());

        fs::write(&current_path, &base).unwrap();
        assert!(qualify(&base_path, &current_path, &[1]).is_err());
        assert!(qualify(&base_path, &current_path, &[BLOCK * 2]).is_err());
        let _ = fs::remove_dir_all(dir);
    }
}

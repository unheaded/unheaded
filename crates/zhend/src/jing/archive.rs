// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis.
//! Append-only archive for L3 cold fragments.
//!
//! Format: sequential entries, each prefixed with length.
//! No index file — scanning is intentional (pilgrimage).
//!
//! ```text
//! ┌──────────┬────────────────────┐
//! │ len: u32 │ fragment (bincode) │  ← entry 0
//! ├──────────┼────────────────────┤
//! │ len: u32 │ fragment (bincode) │  ← entry 1
//! ├──────────┼────────────────────┤
//! │ ...      │ ...                │
//! └──────────┴────────────────────┘
//! ```
//!
//! Reads require sequential scan. This is BY DESIGN.
//!
//! A crash in an append leaves part of an entry at the end. `open` moves such
//! a tail to `<archive>.torn-<offset>`, so that the next append starts on an
//! entry boundary; a scan stops at one.

use std::fs::{File, OpenOptions};
use std::io::{self, BufReader, Read, Seek, SeekFrom, Write};
use std::path::{Path, PathBuf};
use std::sync::Mutex;

use crate::pu::codec;
use crate::pu::fragment::{Fragment, FragmentId, Tier};
use crate::{ZhenError, ZhenResult};

/// Append-only archive for cold (Jing) fragments.
pub struct Archive {
    path: PathBuf,
    /// One append at a time.
    append: Mutex<()>,
}

/// Largest entry: a longer length in the file is damage.
const MAX_ENTRY_BYTES: usize = 64 * 1024 * 1024;

/// The next entry's bytes; `None` at the end of the file or at a damaged tail.
fn next_entry(reader: &mut impl Read) -> io::Result<Option<Vec<u8>>> {
    let mut len_buf = [0u8; 4];
    match reader.read_exact(&mut len_buf) {
        Ok(()) => {}
        Err(e) if e.kind() == io::ErrorKind::UnexpectedEof => return Ok(None),
        Err(e) => return Err(e),
    }
    let len = u32::from_le_bytes(len_buf) as usize;
    if len > MAX_ENTRY_BYTES {
        tracing::warn!(len, "Jing archive: entry length out of range, scan stops");
        return Ok(None);
    }
    let mut entry = vec![0u8; len];
    match reader.read_exact(&mut entry) {
        Ok(()) => Ok(Some(entry)),
        Err(e) if e.kind() == io::ErrorKind::UnexpectedEof => {
            tracing::warn!(len, "Jing archive: incomplete last entry, scan stops");
            Ok(None)
        }
        Err(e) => Err(e),
    }
}

/// Where the last whole entry ends.
fn whole_entries_end(file: &mut File) -> io::Result<u64> {
    let size = file.metadata()?.len();
    let mut reader = BufReader::new(file);
    let mut end = 0u64;
    let mut len_buf = [0u8; 4];
    while size - end >= 4 {
        reader.read_exact(&mut len_buf)?;
        let len = u32::from_le_bytes(len_buf) as u64;
        if len > MAX_ENTRY_BYTES as u64 || len > size - end - 4 {
            break;
        }
        reader.seek_relative(len as i64)?;
        end += 4 + len;
    }
    Ok(end)
}

impl Archive {
    /// Open or create an archive file.
    pub fn open(path: &Path) -> ZhenResult<Self> {
        // Ensure parent directory exists.
        if let Some(parent) = path.parent() {
            std::fs::create_dir_all(parent)?;
        }

        // Create file if it doesn't exist.
        let mut file = OpenOptions::new()
            .create(true)
            .read(true)
            .append(true)
            .open(path)?;

        let end = whole_entries_end(&mut file)?;
        let size = file.metadata()?.len();
        if end < size {
            let mut name = path.as_os_str().to_owned();
            name.push(format!(".torn-{end}"));
            file.seek(SeekFrom::Start(end))?;
            let mut aside = File::create(&name)?;
            io::copy(&mut file, &mut aside)?;
            aside.sync_all()?;
            file.set_len(end)?;
            file.sync_all()?;
            tracing::error!(
                bytes = size - end,
                moved_to = %Path::new(&name).display(),
                "Jing archive ended in a damaged entry"
            );
        }

        Ok(Self {
            path: path.to_path_buf(),
            append: Mutex::new(()),
        })
    }

    /// Append a fragment to the archive. Marks it as Cold tier. It is on disk
    /// after [`Archive::sync`].
    pub fn append(&self, fragment: &mut Fragment) -> ZhenResult<()> {
        // ALL INPUTS HOSTILE.
        if !fragment.verify() {
            return Err(ZhenError::IntegrityFailure {
                hash: fragment.id.to_hex(),
            });
        }

        fragment.tier = Tier::Cold;
        let encoded = codec::encode(fragment)?;
        if encoded.len() > MAX_ENTRY_BYTES {
            return Err(ZhenError::Serialization(format!(
                "fragment of {} bytes is over the archive's entry limit",
                encoded.len()
            )));
        }
        let mut entry = (encoded.len() as u32).to_le_bytes().to_vec();
        entry.extend_from_slice(&encoded);

        let _one = self.append.lock().unwrap_or_else(|e| e.into_inner());
        let mut file = OpenOptions::new().append(true).open(&self.path)?;
        let start = file.metadata()?.len();
        if let Err(e) = file.write_all(&entry) {
            // A full disk: take the part back, or it hides every later entry.
            file.set_len(start)?;
            return Err(e.into());
        }

        tracing::trace!(
            fragment_id = %fragment.id,
            payload_len = fragment.payload_len(),
            "fragment archived to Jing"
        );

        Ok(())
    }

    /// Put every append so far on disk.
    pub fn sync(&self) -> ZhenResult<()> {
        File::open(&self.path)?.sync_all()?;
        Ok(())
    }

    /// Pilgrimage: scan the entire archive looking for a specific fragment.
    ///
    /// This is intentionally O(n). The journey IS the retrieval.
    /// Returns None if the fragment has never been archived.
    pub fn pilgrimage(&self, target: &FragmentId) -> ZhenResult<Option<Fragment>> {
        let file = match File::open(&self.path) {
            Ok(f) => f,
            Err(e) if e.kind() == io::ErrorKind::NotFound => return Ok(None),
            Err(e) => return Err(e.into()),
        };

        let mut reader = BufReader::new(file);
        while let Some(entry_buf) = next_entry(&mut reader)? {
            // decode verifies the hash.
            match codec::decode(&entry_buf) {
                Ok(frag) if frag.id == *target => {
                    tracing::debug!(
                        fragment_id = %target,
                        "pilgrimage complete — fragment found in Jing"
                    );
                    return Ok(Some(frag));
                }
                Ok(_) => continue, // not the one we seek
                Err(_) => {
                    tracing::warn!("skipping corrupt entry in Jing archive");
                    continue;
                }
            }
        }

        Ok(None)
    }

    /// Scan the entire archive, returning all fragment IDs.
    /// Used for deduplication checks and strata snapshots.
    pub fn scan_ids(&self) -> ZhenResult<Vec<FragmentId>> {
        let file = match File::open(&self.path) {
            Ok(f) => f,
            Err(e) if e.kind() == io::ErrorKind::NotFound => return Ok(vec![]),
            Err(e) => return Err(e.into()),
        };

        let mut reader = BufReader::new(file);
        let mut ids = Vec::new();

        while let Some(entry_buf) = next_entry(&mut reader)? {
            if let Ok(frag) = codec::decode(&entry_buf) {
                ids.push(frag.id);
            }
        }

        Ok(ids)
    }

    /// Archive file size in bytes.
    pub fn size_bytes(&self) -> ZhenResult<u64> {
        match std::fs::metadata(&self.path) {
            Ok(meta) => Ok(meta.len()),
            Err(e) if e.kind() == io::ErrorKind::NotFound => Ok(0),
            Err(e) => Err(e.into()),
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use tempfile::TempDir;

    fn test_archive() -> (Archive, TempDir) {
        let tmp = TempDir::new().unwrap();
        let path = tmp.path().join("jing.archive");
        let archive = Archive::open(&path).unwrap();
        (archive, tmp)
    }

    #[test]
    fn test_append_and_pilgrimage() {
        let (archive, _tmp) = test_archive();

        let mut frag = Fragment::new(b"ancient wisdom".to_vec(), vec![], None);
        let id = frag.id.clone();
        archive.append(&mut frag).unwrap();

        let found = archive.pilgrimage(&id).unwrap();
        assert!(found.is_some());
        assert_eq!(found.unwrap().payload, b"ancient wisdom");
    }

    #[test]
    fn test_pilgrimage_not_found() {
        let (archive, _tmp) = test_archive();

        let mut frag = Fragment::new(b"stored".to_vec(), vec![], None);
        archive.append(&mut frag).unwrap();

        let missing_id = FragmentId::from_payload(b"never stored");
        let found = archive.pilgrimage(&missing_id).unwrap();
        assert!(found.is_none());
    }

    #[test]
    fn test_scan_ids() {
        let (archive, _tmp) = test_archive();

        let mut f1 = Fragment::new(b"first".to_vec(), vec![], None);
        let mut f2 = Fragment::new(b"second".to_vec(), vec![], None);
        let mut f3 = Fragment::new(b"third".to_vec(), vec![], None);

        archive.append(&mut f1).unwrap();
        archive.append(&mut f2).unwrap();
        archive.append(&mut f3).unwrap();

        let ids = archive.scan_ids().unwrap();
        assert_eq!(ids.len(), 3);
    }

    #[test]
    fn test_empty_archive() {
        let (archive, _tmp) = test_archive();
        let ids = archive.scan_ids().unwrap();
        assert!(ids.is_empty());
        assert_eq!(archive.size_bytes().unwrap(), 0);
    }

    // A crash in an append: every length of the last entry that can be left.
    #[test]
    fn a_torn_tail_hides_nothing_before_or_after_it() {
        let (archive, tmp) = test_archive();
        let path = tmp.path().join("jing.archive");
        let mut first = Fragment::new(b"first".to_vec(), vec![], None);
        let mut torn = Fragment::new(b"torn".to_vec(), vec![], None);
        archive.append(&mut first).unwrap();
        let whole = archive.size_bytes().unwrap();
        archive.append(&mut torn).unwrap();
        let bytes = std::fs::read(&path).unwrap();

        for cut in whole as usize + 1..bytes.len() {
            std::fs::write(&path, &bytes[..cut]).unwrap();
            // A scan by a process that has it open.
            assert_eq!(archive.scan_ids().unwrap(), [first.id.clone()], "{cut}");
            assert!(archive.pilgrimage(&torn.id).unwrap().is_none(), "{cut}");

            let again = Archive::open(&path).unwrap();
            assert_eq!(again.size_bytes().unwrap(), whole, "{cut}");
            let aside = tmp.path().join(format!("jing.archive.torn-{whole}"));
            assert_eq!(std::fs::read(aside).unwrap(), &bytes[whole as usize..cut]);
            let mut next = Fragment::new(b"next".to_vec(), vec![], None);
            again.append(&mut next).unwrap();
            assert!(again.pilgrimage(&first.id).unwrap().is_some(), "{cut}");
            assert!(again.pilgrimage(&next.id).unwrap().is_some(), "{cut}");
        }
    }

    #[test]
    fn test_tampered_fragment_rejected() {
        let (archive, _tmp) = test_archive();
        let mut frag = Fragment::new(b"legit".to_vec(), vec![], None);
        frag.payload = b"tampered".to_vec();
        assert!(archive.append(&mut frag).is_err());
    }
}

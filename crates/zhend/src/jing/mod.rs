// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis.
//! # Jing (經) — The Classics / Deep Archive
//!
//! L3 cold storage. Append-only log of ancient fragments.
//! Access requires pilgrimage — slow, intentional, traversal-based.
//!
//! Jing is the geological bedrock. The oldest strata. Knowledge that
//! hasn't been accessed in weeks or months but NEVER dies.
//!
//! Design: one append-only file, read by scanning it; never compacted. Only a
//! damaged tail is ever taken off, and that is kept in a file beside it.
//! The Library does not burn pages.

pub mod archive;
pub mod pilgrimage;

pub use archive::Archive;

-- SPDX-License-Identifier: GPL-3.0-or-later
-- Copyright (c) 2026 Stevie Bellis.
-- The Well: an approval may be signed with ML-DSA-87, unheaded_zhen
-- (ADR-159; S-CNSA-NOW Steps 73 and 88).
--
-- 062 holds approval_sig to exactly 3309 bytes, an ML-DSA-65 signature. New
-- approver keys are ML-DSA-87, whose signatures are 4627 bytes, so the first
-- approval signed with one would be refused here after the person had already
-- touched their security key. The CHECK now admits exactly the two sizes.
-- Which of them is good is the executor's to say, as before: the Well does
-- not know the key (pkg/zhenapproval), and the crypto policy ends ML-DSA-65
-- on accept_mldsa65_until. Rows already signed stay valid.
--
-- Everything else in the constraint is 062's, word for word. Writer, access
-- path, volume and retention: 062's and 052's.
--
-- Lock plan: DROP and ADD CONSTRAINT NOT VALID are catalog updates under a
-- short ACCESS EXCLUSIVE, bounded by lock_timeout; VALIDATE runs in a second
-- statement on a small table. Rollback: a later numbered migration restores
-- 062's constraint once no row holds a 4627-byte signature. Proof:
-- scripts/well/test-zhen-confirm.sh, section 9.

SET lock_timeout = '5s';

ALTER TABLE zhen_pending_confirmations DROP CONSTRAINT zhen_pending_confirmations_signed_check;
ALTER TABLE zhen_pending_confirmations ADD CONSTRAINT zhen_pending_confirmations_signed_check
    CHECK ((approval_sig IS NULL) = (approval_signed_at IS NULL)
           -- a device signature only beside the approver's; the approver's alone is
           -- allowed: per_action_device_signature may be off (ADR-156 S1).
           AND (approval_device_sig IS NULL OR approval_sig IS NOT NULL)
           AND (approval_device_sig IS NULL OR octet_length(approval_device_sig) BETWEEN 64 AND 1024)
           AND (approval_sig IS NULL OR (octet_length(approval_sig) IN (3309, 4627) AND status NOT IN ('pending', 'denied', 'expired')))
           AND (exec_claimed_at IS NULL OR approval_sig IS NOT NULL)) NOT VALID;
ALTER TABLE zhen_pending_confirmations VALIDATE CONSTRAINT zhen_pending_confirmations_signed_check;

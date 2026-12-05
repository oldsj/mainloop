/**
 * Owner instructions (docs/specs/owner-instructions.md): the owner's standing instructions for
 * every agent in every project. Validated at the boundary against the contract's shape.
 */
import { z } from 'zod';
import type { components } from '@/api';

export type OwnerInstructions = components['schemas']['OwnerInstructions'];

/** One object: a bad one fails the section rather than being shown in part. */
export const ownerInstructionsSchema: z.ZodType<OwnerInstructions> = z.object({
  version: z.number().int().nonnegative(),
  text: z.string(),
  max_bytes: z.number().int().positive(),
  updated_at: z.string().nullable()
});

export const OWNER_INSTRUCTIONS_EXPLANATION =
  "Standing instructions for every agent in every project, added to each new task's brief and the main session's context. A project's own instructions come after them and win where they differ.";

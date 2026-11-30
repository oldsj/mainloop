import { z } from 'zod';

/**
 * The Board's filters, kept in the URL so a link or a reload shows the same view. A value that
 * cannot be read is dropped to its default, never a failed page.
 */
export const boardSearch = z.object({
  /** A project id, or `none`. Unset: every project. */
  project: z.string().optional().catch(undefined),
  /** One swimlane per project. */
  lanes: z.boolean().optional().catch(undefined),
  /** Leave out proof and test projects. */
  hideTests: z.boolean().optional().catch(undefined),
  /** Show standing supervisors that are at rest. */
  idle: z.boolean().optional().catch(undefined)
});

export type BoardSearch = z.infer<typeof boardSearch>;

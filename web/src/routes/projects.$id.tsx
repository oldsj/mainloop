import { createFileRoute } from '@tanstack/react-router';
import { ProjectPage } from '@/features/projects';
import { TaskTree } from '@/features/tasks';
import { useTaskList } from '@/features/tasks/queries';
import { stuckSessionsOf } from '@/lib/taskState';

export const Route = createFileRoute('/projects/$id')({
  component: Project
});

function Project() {
  const { id } = Route.useParams();
  const tasks = useTaskList();
  // Keyed so that moving to another project remounts the page, and its drafts and notices do not carry over.
  return (
    <ProjectPage
      key={id}
      id={id}
      tasks={<TaskTree projectId={id} />}
      stuckSessions={stuckSessionsOf(tasks.data ?? [])}
    />
  );
}

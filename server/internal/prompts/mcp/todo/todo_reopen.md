Open a done Persona to-do again, when the user says it is not done after all. The user's own to-do is reopened at once; a task's, or one agents worked on, is confirmed on the phone first. With resume true and text, also resumes its latest stopped Agent in the same session after one confirmation (or starts a successor via task_plan with continues instead).{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "required": ["id"],
  "properties": {
    "id": {
      "type": "string",
      "description": "the to-do's id (todo_…), as todo_list gives it"
    },
    "resume": {
      "type": "boolean",
      "description": "reopen and resume this to-do's latest stopped Agent in the same session (requires text)"
    },
    "resume_why": {
      "type": "string",
      "description": "with resume: why this Agent's own context is needed (shown on the confirmation card)"
    },
    "resume_session": {
      "type": "string",
      "description": "with resume: optional session_id guard; must match the to-do's latest stopped Agent"
    },
    "text": {
      "type": "string",
      "description": "with resume: first message sent when the stopped Agent resumes"
    }
  }
}
```

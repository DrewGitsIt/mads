import { requestOpenSettings } from "../../appNavigation";
import { requestNotesFocus } from "../settings/state/updateStore";

/** Show Settings → About with the release notes in view. */
export function openUpdateNotes(): void {
  requestNotesFocus();
  requestOpenSettings("about");
}

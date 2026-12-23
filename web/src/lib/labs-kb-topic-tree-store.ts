import { uiLabStorageKey } from "./labs-catalog";
import { uiLabPreference } from "./ui-lab-preferences";

export const KB_TOPIC_TREE_KEY = uiLabStorageKey("kb_topic_tree");
const preference = uiLabPreference("kb_topic_tree");
export const kbTopicTree = preference.read;
export const subscribeKbTopicTree = preference.subscribe;

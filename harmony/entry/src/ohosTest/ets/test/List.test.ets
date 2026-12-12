import performanceAndLeaksTests from './PerformanceAndLeaks.test';
import conversationGroupsTests from './ConversationGroups.test';
import wave30FlagshipE2ETests from './Wave30FlagshipE2E.test';
import nativeScreenVideoTests from './NativeScreenVideo.test';
import reviewAndReclaimTests from './ReviewAndReclaim.test';
import wave35MegaE2ETests from './Wave35MegaE2E.test';

export default function testsuite(): void {
  performanceAndLeaksTests();
  conversationGroupsTests();
  wave30FlagshipE2ETests();
  nativeScreenVideoTests();
  reviewAndReclaimTests();
  wave35MegaE2ETests();
}

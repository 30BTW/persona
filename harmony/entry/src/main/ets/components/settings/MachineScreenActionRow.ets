import { ButtonStyles } from '../../design/Controls';
import { tr } from '../../design/Strings';

/**
 * Leaf settings action row for opening a computer screen from Settings -> Machines.
 * Lives under `components/settings/` so Settings -> Machines uses a unique literal ID
 * (`settings.machines.screen`) disjoint from `MachineDirectory.ets` (`machines.screen`).
 */
@ComponentV2
export struct MachineScreenActionRow {
  @Param onOpenScreen: () => void = () => {};

  build() {
    Button(tr('computer_screen_open'))
      .attributeModifier(ButtonStyles.secondary)
      .width('100%')
      .onClick(() => this.onOpenScreen())
      .id('settings.machines.screen')
  }
}

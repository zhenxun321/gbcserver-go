package com.gbc.plugin.fabric1201.mixin;

import com.gbc.plugin.core.GBCEngine;
import com.gbc.plugin.fabric1201.GBCFabric1201Mod;
import com.mojang.brigadier.ParseResults;
import net.minecraft.commands.CommandSourceStack;
import net.minecraft.commands.Commands;
import net.minecraft.network.chat.Component;
import org.spongepowered.asm.mixin.Mixin;
import org.spongepowered.asm.mixin.injection.At;
import org.spongepowered.asm.mixin.injection.Inject;
import org.spongepowered.asm.mixin.injection.callback.CallbackInfoReturnable;

@Mixin(Commands.class)
public abstract class CommandsMixin {
    @Inject(method = "performCommand", at = @At("HEAD"), cancellable = true)
    private void gbc$interceptVanillaWhitelistCommand(
            ParseResults<CommandSourceStack> parseResults,
            String command,
            CallbackInfoReturnable<Integer> cir) {
        if (GBCFabric1201Mod.shouldBlockVanillaWhitelistCommand(command)) {
            parseResults.getContext().getSource().sendFailure(
                    Component.literal(GBCEngine.WHITELIST_TAKEOVER_COMMAND_MESSAGE));
            cir.setReturnValue(0);
        }
    }
}
